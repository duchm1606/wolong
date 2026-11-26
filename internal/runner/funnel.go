package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

// The runner's side of the Scout Ambiguity Funnel. A scout or a builder that
// meets an ambiguity reports it in its final answer, and the runner turns that
// answer into ledger facts through Core:
//
//   - one line starting with the word ASSUMPTION, a colon and a sentence is an
//     internal technical assumption (recorded, work carries on);
//   - one line starting with the word NEEDS_DECISION, a colon and a single-line
//     JSON object is a structured question for a human (opened as a decision, the
//     dependent work parks until it is ruled).
//
// The seat's answer is untrusted data. Everything here fails closed: output that
// is an echo of the prompt, malformed, oversized or trying to mint a reserved
// choice is dropped (and said so on the task's tail), never turned into a
// decision, and never able to crash the runner. Core re-validates every field.

const (
	keyAssumption    = "ASSUMPTION:"
	keyNeedsDecision = "NEEDS_DECISION:"

	// Per-run caps on what one seat may put in the ledger.
	maxRunAssumptions = 20
	maxPacketChoices  = 10
	maxPacketEvidence = 20
)

var choiceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// reservedChoiceIDs are the choice ids a ledger ruling gives a meaning to. A
// seat may never offer one of them, whatever its letter case.
var reservedChoiceIDs = []string{core.ChoiceAbortTask, core.ChoiceGrantWrite, core.ChoiceKeepReadOnly, core.ChoiceRetryFresh}

// funnelReport is what a seat's answer asked of the ledger.
type funnelReport struct {
	assumptions []string
	// decision is the first well-formed packet (a scout bundles every value gap
	// into ONE decision); nil when there is none.
	decision *packet
	// dropped says, for each reported item that was not accepted, why.
	dropped []string
}

// packet is a parsed needs_decision.
type packet struct {
	summary  string
	choices  []contract.Choice
	def      string
	cost     string
	evidence []string
}

type wirePacket struct {
	Question      string       `json:"question"`
	Summary       string       `json:"summary"`
	Choices       []wireChoice `json:"choices"`
	Default       string       `json:"default"`
	CostOfWaiting string       `json:"costOfWaiting"`
	Evidence      []string     `json:"evidence"`
}

type wireChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// parseFunnel reads the funnel lines of a seat's answer. prompt is what the seat
// was sent: an echoed copy of it is not an answer (see stripEchoedPrompt), and a
// line the prompt itself carries is never one either.
func parseFunnel(out, prompt string) funnelReport {
	var rep funnelReport
	out = dropTruncatedPartialLine(out)
	out, own := stripEchoedPrompt(out, prompt)
	seen := map[string]bool{}
	for _, line := range strings.Split(out, "\n") {
		l := strings.TrimSpace(line)
		if own[l] {
			continue
		}
		candidate := trimVerdictDecoration(l)
		upper := strings.ToUpper(candidate)
		switch {
		case strings.HasPrefix(upper, keyAssumption):
			text := funnelText(candidate[len(keyAssumption):])
			switch {
			case text == "":
				rep.dropped = append(rep.dropped, "an ASSUMPTION line with no text")
			case seen[text]:
			case len(rep.assumptions) >= maxRunAssumptions:
				rep.dropped = append(rep.dropped, fmt.Sprintf("more than %d assumptions in one run", maxRunAssumptions))
			default:
				seen[text] = true
				rep.assumptions = append(rep.assumptions, text)
			}
		case strings.HasPrefix(upper, keyNeedsDecision):
			p, err := parsePacket(candidate[len(keyNeedsDecision):])
			switch {
			case err != nil:
				rep.dropped = append(rep.dropped, "a NEEDS_DECISION line that is not a valid packet: "+err.Error())
			case rep.decision != nil:
				rep.dropped = append(rep.dropped, "a second NEEDS_DECISION (a run asks one bundled question)")
			default:
				rep.decision = p
			}
		}
	}
	return rep
}

// funnelText folds a reported sentence to one line with the markdown decoration
// a model wraps around a label removed.
func funnelText(s string) string {
	return strings.Join(strings.Fields(strings.TrimLeft(s, "*` \t")), " ")
}

// parsePacket validates one NEEDS_DECISION payload the way Core will, so a
// hostile or half-written packet is dropped here with a reason instead of being
// sent; Core still re-checks every field and bound.
func parsePacket(raw string) (*packet, error) {
	raw = strings.TrimRight(strings.TrimLeft(raw, "*` \t"), "*` \t")
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	var w wirePacket
	if err := dec.Decode(&w); err != nil {
		return nil, fmt.Errorf("not a single JSON object (%s)", clip(err.Error(), 80))
	}
	var more json.RawMessage
	if err := dec.Decode(&more); err != io.EOF {
		return nil, fmt.Errorf("text after the JSON object")
	}
	question, summary := strings.TrimSpace(w.Question), strings.TrimSpace(w.Summary)
	if question != "" && summary != "" && question != summary {
		return nil, fmt.Errorf("question and summary disagree")
	}
	if question == "" {
		question = summary
	}
	p := &packet{summary: question, def: strings.TrimSpace(w.Default), cost: strings.TrimSpace(w.CostOfWaiting)}
	switch {
	case p.summary == "":
		return nil, fmt.Errorf("no question")
	case len(w.Choices) < 2 || len(w.Choices) > maxPacketChoices:
		return nil, fmt.Errorf("needs between 2 and %d choices", maxPacketChoices)
	case p.cost == "":
		return nil, fmt.Errorf("no costOfWaiting")
	case len(w.Evidence) == 0 || len(w.Evidence) > maxPacketEvidence:
		return nil, fmt.Errorf("needs between 1 and %d evidence citations", maxPacketEvidence)
	}
	ids := map[string]bool{}
	for _, c := range w.Choices {
		id, label := strings.TrimSpace(c.ID), strings.TrimSpace(c.Label)
		switch {
		case !choiceIDPattern.MatchString(id):
			return nil, fmt.Errorf("choice id %q is not letters, digits, underscore or hyphen", clip(id, 40))
		case ids[id]:
			return nil, fmt.Errorf("duplicate choice id %q", id)
		case label == "":
			return nil, fmt.Errorf("choice %q has no label", id)
		}
		for _, reserved := range reservedChoiceIDs {
			if strings.EqualFold(id, reserved) {
				return nil, fmt.Errorf("choice id %q is reserved for ledger rulings", id)
			}
		}
		ids[id] = true
		p.choices = append(p.choices, contract.Choice{ChoiceID: id, Label: label})
	}
	if !ids[p.def] {
		return nil, fmt.Errorf("default %q is not one of the choices", clip(p.def, 40))
	}
	for _, e := range w.Evidence {
		if e = strings.TrimSpace(e); e == "" {
			return nil, fmt.Errorf("an evidence citation is blank")
		}
		p.evidence = append(p.evidence, e)
	}
	return p, nil
}

// funnelKey is the idempotency key of one reported item: stable across a re-run
// of the same seat at the same lease epoch, so a retry never duplicates a record.
func funnelKey(kind, taskID string, epoch int, content string) string {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%d\x00%s", kind, taskID, epoch, content)))
	return kind + "_" + hex.EncodeToString(sum[:16])
}

func (p *packet) canonical() string {
	b, _ := json.Marshal(struct {
		S string
		C []contract.Choice
		D string
		W string
		E []string
	}{p.summary, p.choices, p.def, p.cost, p.evidence})
	return string(b)
}

// funnelOutcome is what consuming a seat's answer did to the task.
type funnelOutcome struct {
	// parked: a decision was opened (or was already open for this very packet),
	// so Core parked the task and the caller must stop its cycle.
	parked bool
	// fenced: Core refused because this runner no longer holds the task.
	fenced bool
}

// consumeFunnel records the assumptions a seat reported and opens the one
// decision it asked, at the lease epoch the seat ran under (0: a read-only
// scout). A refusal from Core never fails the seat's cycle: it is logged and
// written to the tail, and the cycle goes on as if the line had not been there.
func (r *Runner) consumeFunnel(t contract.RunnableTask, epoch int, seatID, out, prompt string) funnelOutcome {
	say := r.emitter(t.TaskID, seatID)
	rep := parseFunnel(out, prompt)
	for _, why := range rep.dropped {
		say("funnel_dropped", "ignored "+why)
	}
	var res funnelOutcome
	for _, text := range rep.assumptions {
		c, cancel := bg()
		a, err := r.cfg.Engine.RecordAssumption(c, r.cfg.HostID, contract.AssumptionInput{
			TaskID: t.TaskID, LeaseEpoch: epoch, DedupKey: funnelKey("asm", t.TaskID, epoch, text), Text: text,
		})
		cancel()
		if err != nil {
			if fenced(err) {
				r.logf("funnel %s: the lease no longer allows recording: %v", t.TaskID, err)
				res.fenced = true
				return res
			}
			r.logf("funnel %s: assumption refused: %v", t.TaskID, err)
			say("funnel_dropped", "an assumption Core refused: "+clip(err.Error(), 160))
			continue
		}
		say("assumption", fmt.Sprintf("%s: %s", a.ID, clip(a.Text, 200)))
	}
	if rep.decision == nil {
		return res
	}
	p := rep.decision
	c, cancel := bg()
	defer cancel()
	ref, err := r.cfg.Engine.OpenHostDecision(c, r.cfg.HostID, contract.HostDecisionInput{
		TaskID: t.TaskID, LeaseEpoch: epoch, DedupKey: funnelKey("dec", t.TaskID, epoch, p.canonical()),
		Summary: p.summary, Evidence: p.evidence, Choices: p.choices, DefaultChoiceID: p.def, CostOfWaiting: p.cost,
	})
	if err != nil {
		if fenced(err) {
			r.logf("funnel %s: the lease no longer allows a decision: %v", t.TaskID, err)
			res.fenced = true
			return res
		}
		r.logf("funnel %s: decision refused: %v", t.TaskID, err)
		say("funnel_dropped", "a decision Core refused: "+clip(err.Error(), 160))
		return res
	}
	say("needs_decision", fmt.Sprintf("decision %s opened: %s", ref.DecisionID, clip(p.summary, 200)))
	res.parked = true
	return res
}
