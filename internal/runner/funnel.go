package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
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

	// Per-run cap on how many assumptions one seat may put in the ledger.
	maxRunAssumptions = 20
	// The packet bounds are Core's own (a drift test in this package compares them
	// with Core's exported ones): a packet that passes here is not refused for its
	// size there. They are copied, not imported, because the runner never imports Core.
	maxPacketChoices  = 10
	maxPacketEvidence = 20

	maxAssumptionBytes    = 2000
	maxSummaryBytes       = 1000
	maxEvidenceBytes      = 1000
	maxCostOfWaitingBytes = 500
	maxChoiceLabelBytes   = 200

	// Failure families of a builder cycle that asked a question the ledger did
	// not take. They are failed cycles, so a builder that keeps doing it trips the
	// stuck-loop breaker instead of being relaunched forever.
	FamilyDecisionRejected = "funnel_decision_rejected"
	FamilyDecisionReasked  = "funnel_decision_reasked"
	// FamilyDecisionMultiple: the seat asked more than one question in one
	// answer. A park episode asks exactly one, so none was opened.
	FamilyDecisionMultiple = "funnel_decision_multiple"

	// maxQuotedQuestions bounds the questions a multi-ask rejection quotes back.
	maxQuotedQuestions = 5
)

var choiceIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// reservedChoiceIDs are the choice ids a ledger ruling gives a meaning to. A
// seat may never offer one of them, whatever its letter case.
var reservedChoiceIDs = []string{"abort_task", "grant_write", "keep_read_only", "retry_fresh"}

// funnelReport is what a seat's answer asked of the ledger.
type funnelReport struct {
	assumptions []string
	// decision is THE question of the run: the one well-formed packet of an
	// answer that has exactly one NEEDS_DECISION line; nil otherwise.
	decision *packet
	// asks are every NEEDS_DECISION line of the answer, in order, as a short
	// description of the question each one asked. More than one is a multi-ask:
	// one park episode asks exactly one question, so none of them is opened and
	// the caller rejects the answer instead of silently keeping the first.
	asks []string
	// dropped says, for each reported item that was not accepted, why.
	dropped []string
	// badDecisions says why each NEEDS_DECISION line that was not a valid packet
	// was dropped (the other half of dropped for questions: a builder that asked
	// one and had none accepted must not be taken as having asked nothing).
	badDecisions []string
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
		candidate := trimVerdictDecoration(strings.TrimLeft(l, "-> \t"))
		switch {
		case hasKeyword(candidate, keyAssumption):
			text := funnelText(candidate[len(keyAssumption):])
			switch {
			case text == "":
				rep.dropped = append(rep.dropped, "an ASSUMPTION line with no text")
			case !validFunnelText(text, maxAssumptionBytes):
				rep.dropped = append(rep.dropped, fmt.Sprintf("an ASSUMPTION longer than %d bytes (or not valid text)", maxAssumptionBytes))
			case seen[text]:
			case len(rep.assumptions) >= maxRunAssumptions:
				rep.dropped = append(rep.dropped, fmt.Sprintf("more than %d assumptions in one run", maxRunAssumptions))
			default:
				seen[text] = true
				rep.assumptions = append(rep.assumptions, text)
			}
		case hasKeyword(candidate, keyNeedsDecision):
			p, err := parsePacket(candidate[len(keyNeedsDecision):])
			switch {
			case err != nil:
				why := "a NEEDS_DECISION line that is not a valid packet: " + err.Error()
				rep.dropped = append(rep.dropped, why)
				rep.badDecisions = append(rep.badDecisions, why)
				rep.asks = append(rep.asks, "(malformed) "+clip(funnelText(candidate[len(keyNeedsDecision):]), 160))
			default:
				rep.asks = append(rep.asks, clip(p.summary, 160))
				if rep.decision == nil {
					rep.decision = p
				}
			}
		}
	}
	if len(rep.asks) > 1 {
		rep.decision = nil // a multi-ask opens nothing: see consumeFunnel
	}
	return rep
}

// quotedAsks renders the questions of a multi-ask, numbered and bounded.
func quotedAsks(asks []string) string {
	shown := asks
	if len(shown) > maxQuotedQuestions {
		shown = shown[:maxQuotedQuestions]
	}
	parts := make([]string, len(shown))
	for i, q := range shown {
		parts[i] = fmt.Sprintf("%d) %q", i+1, q)
	}
	out := strings.Join(parts, " ")
	if n := len(asks) - len(shown); n > 0 {
		out += fmt.Sprintf(" and %d more", n)
	}
	return out
}

// hasKeyword reports whether line starts with key, ASCII letter case ignored.
// (Unicode case folding is deliberately not used: it would let a character that
// merely uppercases to an ASCII letter pass for the keyword, at a byte offset
// that is not the keyword's length.)
func hasKeyword(line, key string) bool {
	if len(line) < len(key) {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := line[i]
		if c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		if c != key[i] {
			return false
		}
	}
	return true
}

// validFunnelText is Core's rule for one reported text field: not blank, within
// max bytes, valid UTF-8, no NUL.
func validFunnelText(s string, max int) bool {
	return strings.TrimSpace(s) != "" && len(s) <= max && utf8.ValidString(s) && !strings.ContainsRune(s, 0)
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
	case !validFunnelText(p.summary, maxSummaryBytes):
		return nil, fmt.Errorf("the question is longer than %d bytes or not valid text", maxSummaryBytes)
	case len(w.Choices) < 2 || len(w.Choices) > maxPacketChoices:
		return nil, fmt.Errorf("needs between 2 and %d choices", maxPacketChoices)
	case p.cost == "":
		return nil, fmt.Errorf("no costOfWaiting")
	case !validFunnelText(p.cost, maxCostOfWaitingBytes):
		return nil, fmt.Errorf("costOfWaiting is longer than %d bytes or not valid text", maxCostOfWaitingBytes)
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
		case !validFunnelText(label, maxChoiceLabelBytes):
			return nil, fmt.Errorf("the label of choice %q is longer than %d bytes or not valid text", id, maxChoiceLabelBytes)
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
		if !validFunnelText(e, maxEvidenceBytes) {
			return nil, fmt.Errorf("an evidence citation is longer than %d bytes or not valid text", maxEvidenceBytes)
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
	// rejected, when set, says why the seat asked a question the ledger did not
	// take (a NEEDS_DECISION line that was dropped as malformed or oversized, one
	// Core refused, or one that was already ruled), and family is the failure
	// family a builder cycle is failed under. The caller must not treat the
	// seat's work as finished: a builder that asked and got no question opened
	// has no right to have its work committed, verified and accepted.
	rejected string
	family   string
}

// consumeFunnel records the assumptions a seat reported and opens the one
// decision it asked, at the lease epoch the seat ran under (0: a read-only
// scout). Nothing here fails the seat's cycle by itself: a refusal from Core is
// logged and written to the tail, and the outcome tells the caller what it was
// (a builder fails its cycle on a rejected question; a scout just moves on).
func (r *Runner) consumeFunnel(t contract.RunnableTask, epoch int, seatID, out, prompt string) funnelOutcome {
	taskID := t.TaskID
	say := r.emitter(taskID, seatID)
	rep := parseFunnel(out, prompt)
	for _, why := range rep.dropped {
		say("funnel_dropped", "ignored "+why)
	}
	var res funnelOutcome
	for _, text := range rep.assumptions {
		c, cancel := bg()
		a, err := r.cfg.Core.RecordAssumption(c, contract.AssumptionInput{
			TaskID: taskID, LeaseEpoch: epoch, DedupKey: funnelKey("asm", taskID, epoch, text), Text: text,
		})
		cancel()
		if err != nil {
			if fenced(err) {
				r.logf("funnel %s: the lease no longer allows recording: %v", taskID, err)
				res.fenced = true
				return res
			}
			r.logf("funnel %s: assumption refused: %v", taskID, err)
			say("funnel_dropped", "an assumption Core refused: "+clip(err.Error(), 160))
			continue
		}
		say("assumption", fmt.Sprintf("%s: %s", a.ID, clip(a.Text, 200)))
	}
	if len(rep.asks) > 1 {
		// One park episode asks exactly one question. Opening the first and dropping
		// the rest would lose a gap without anyone noticing, so nothing is opened: the
		// operator sees every question on the tail, and a builder's cycle fails with
		// all of them quoted back, so the next attempt asks one and keeps the others.
		say("funnel_rejected", fmt.Sprintf("the seat asked %d questions in one answer; one park episode asks exactly one, so none was opened: %s", len(rep.asks), quotedAsks(rep.asks)))
		res.rejected = fmt.Sprintf("you wrote %d NEEDS_DECISION lines in one answer, so NO question was asked: a run asks exactly one. Your questions were: %s. Ask again with exactly one NEEDS_DECISION line, bundling into its choices only what one reply can settle; keep every independent question for a later run, after this one is ruled", len(rep.asks), quotedAsks(rep.asks))
		res.family = FamilyDecisionMultiple
		return res
	}
	if rep.decision == nil {
		if len(rep.badDecisions) > 0 {
			res.rejected = "your NEEDS_DECISION was not accepted, so no question was asked: " + rep.badDecisions[0] + ". Write it as ONE line: the keyword, a colon and a single-line JSON object within the size limits"
			res.family = FamilyDecisionRejected
		}
		return res
	}
	p := rep.decision
	c, cancel := bg()
	defer cancel()
	ref, err := r.cfg.Core.OpenHostDecision(c, contract.HostDecisionInput{
		TaskID: taskID, LeaseEpoch: epoch, DedupKey: funnelKey("dec", taskID, epoch, p.canonical()),
		Summary: p.summary, Evidence: p.evidence, Choices: p.choices, DefaultChoiceID: p.def, CostOfWaiting: p.cost,
	})
	if err != nil {
		if fenced(err) {
			r.logf("funnel %s: the lease no longer allows a decision: %v", taskID, err)
			res.fenced = true
			return res
		}
		r.logf("funnel %s: decision refused: %v", taskID, err)
		say("funnel_dropped", "a decision Core refused: "+clip(err.Error(), 160))
		res.rejected = "your NEEDS_DECISION was refused by the ledger, so no question was asked: " + clip(err.Error(), 160)
		res.family = FamilyDecisionRejected
		return res
	}
	if ref.Status != "open" {
		// The same question, already ruled: nothing is parked, and the ruling is
		// in the ledger facts the builder was given. Say so, and do not park.
		say("funnel_dropped", fmt.Sprintf("decision %s was already ruled: not asked again", ref.DecisionID))
		res.rejected = fmt.Sprintf("the question you asked is already ruled (decision %s): the ruling is in the ledger facts, act on it and do not ask it again", ref.DecisionID)
		res.family = FamilyDecisionReasked
		return res
	}
	say("needs_decision", fmt.Sprintf("decision %s opened: %s", ref.DecisionID, clip(p.summary, 200)))
	res.parked = true
	return res
}
