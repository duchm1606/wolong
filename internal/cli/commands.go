package cli

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/duchoang/wolong/internal/contract"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

func addConnectionFlags(fs *flag.FlagSet, globals globalOptions) (api, token *string) {
	defaultAPI, defaultToken := connectionDefaults(globals)
	api = fs.String("api", defaultAPI, "Operator API base URL")
	token = fs.String("token", defaultToken, "local bearer token")
	return api, token
}

func commandContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 10*time.Second)
}

func runPS(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("ps", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	jsonOut := fs.Bool("json", false, "print raw ViewDoc JSON")
	viewOut := fs.Bool("view", false, "print raw ViewDoc JSON")
	positional, err := parseInterspersed(fs, args, "json", "view")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: ps does not accept positional arguments")
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	doc, raw, err := client.fetchView(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *jsonOut || *viewOut {
		stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Fprintln(stdout)
		}
		return 0
	}
	renderPS(stdout, doc)
	return 0
}

// quoteUntrusted renders externally-derived text (ticket titles, decision
// packets, amendments, event summaries) as one double-quoted, escaped token.
// strconv.Quote escapes newlines, ESC and every other control or non-printing
// rune, so such text can neither start a forged status line nor inject
// terminal escape sequences; quoting also makes it visibly data. Callers add
// an explicit [untrusted] label next to the field.
func quoteUntrusted(s string) string { return strconv.Quote(s) }

// untrusted labels and quotes a single untrusted value for a "key: value" line.
func untrusted(s string) string { return "[untrusted] " + quoteUntrusted(s) }

// printable keeps ordinary text readable but escapes newlines, ESC and every
// other non-printing rune, for lines that embed server-supplied strings.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == ' ' || (unicode.IsPrint(r) && r != utf8.RuneError) {
			b.WriteRune(r)
			continue
		}
		q := strconv.QuoteRune(r)
		b.WriteString(q[1 : len(q)-1])
	}
	return b.String()
}

// renderStopState shows a task's stop state exactly as the ledger holds it. Only
// the three states of the contract are ever shown: stop_requested,
// host_confirmed_stopped and lease_revoked_unconfirmed. Anything else (which a
// correct daemon never sends) is shown quoted and flagged, never passed off as a
// state; in particular nothing is ever presented as "killed".
func renderStopState(s *string) string {
	if s == nil {
		return "-"
	}
	if contract.StopState(*s).Valid() {
		return *s
	}
	return "unrecognized:" + strconv.Quote(printable(*s))
}

// orDash renders an empty server-supplied value as "-" and escapes anything else.
func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return printable(s)
}

// renderMillis is a Unix-millisecond instant as UTC RFC 3339.
func renderMillis(ms int64) string { return time.UnixMilli(ms).UTC().Format(time.RFC3339) }

// renderDeadline renders a wait deadline with how far it is from the document's
// own clock ("in 14m59s" / "expired 3s ago"), so it reads the same wherever the
// CLI runs.
func renderDeadline(deadline *int64, generatedAt int64) string {
	if deadline == nil {
		return "-"
	}
	d := time.Duration(*deadline-generatedAt) * time.Millisecond
	rel := "in " + d.Round(time.Second).String()
	if d < 0 {
		rel = "expired " + (-d).Round(time.Second).String() + " ago"
	}
	return renderMillis(*deadline) + " (" + rel + ")"
}

// renderAge is how long before the document was generated an instant was.
func renderAge(at, generatedAt int64) string {
	if at <= 0 {
		return "never"
	}
	d := time.Duration(generatedAt-at) * time.Millisecond
	if d < 0 {
		d = 0
	}
	return d.Round(time.Millisecond).String() + " ago"
}

func renderPS(w io.Writer, doc viewpkg.Doc) {
	fmt.Fprintf(w, "principal: %s (%s)\n", doc.Principal.PrincipalID, doc.Principal.PrincipalKind)
	fmt.Fprintf(w, "summary: %d active, %d parked, %d open decisions\n\n", doc.Summary.TasksActive, doc.Summary.TasksParked, doc.Summary.OpenDecisions)
	fmt.Fprintln(w, "HOSTS")
	if len(doc.Hosts) == 0 {
		fmt.Fprintln(w, "  (no hosts visible to this principal)")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "HOST ID\tSTATUS\tQUOTA\tHARNESSES\tLAST HEARTBEAT")
		for _, h := range doc.Hosts {
			harnesses := "-"
			if len(h.Harnesses) > 0 {
				parts := make([]string, len(h.Harnesses))
				for i, id := range h.Harnesses {
					parts[i] = printable(id)
				}
				harnesses = strings.Join(parts, ",")
			}
			fmt.Fprintf(tw, "%s\t%s\t%d/%d\t%s\t%s\n", printable(h.HostID), printable(h.Status), h.QuotaUsed, h.QuotaLimit, harnesses, renderAge(h.LastHeartbeatAt, doc.GeneratedAt))
		}
		tw.Flush()
	}
	fmt.Fprintln(w, "\nTASKS")
	if len(doc.Board.Rows) == 0 {
		fmt.Fprintln(w, "  (no tasks)")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "TASK ID\tSTATUS\tTIER\tHOME HOST\tEPOCH\tSTOP STATE\tWAIT DEADLINE\tWRITE AUTH\tTITLE (untrusted)")
		for _, r := range doc.Board.Rows {
			write := "no"
			if r.WriteAuthority {
				write = "yes"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%s\t%s\t%s\t%s\n", r.TaskID, r.Status, printable(r.LifecycleTier), orDash(r.HomeHostID), r.LeaseEpoch,
				renderStopState(r.StopState), renderDeadline(r.WaitDeadlineAt, doc.GeneratedAt), write, quoteUntrusted(r.Title))
		}
		tw.Flush()
	}
	fmt.Fprintln(w, "\nDECISIONS")
	if len(doc.DecisionInbox) == 0 {
		fmt.Fprintln(w, "  (no open decisions)")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "DECISION ID\tREV\tTIER\tTASK ID\tSUMMARY (untrusted)")
	for _, d := range doc.DecisionInbox {
		fmt.Fprintf(tw, "%s\t%d\t%s\t%s\t%s\n", d.DecisionID, d.DecisionRevision, d.AuthorityTier, d.TaskID, quoteUntrusted(d.Summary))
	}
	tw.Flush()
}

func runWhy(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("why", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "error: why requires exactly one taskId or decisionId")
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	doc, _, err := client.fetchView(ctx)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if err := renderWhy(stdout, doc, positional[0]); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func findTaskRow(doc viewpkg.Doc, taskID string) (viewpkg.Row, bool) {
	for _, r := range doc.Board.Rows {
		if r.TaskID == taskID {
			return r, true
		}
	}
	return viewpkg.Row{}, false
}

func findInboxItem(doc viewpkg.Doc, decisionID string) (viewpkg.InboxItem, bool) {
	for _, d := range doc.DecisionInbox {
		if d.DecisionID == decisionID {
			return d, true
		}
	}
	return viewpkg.InboxItem{}, false
}

func taskMentioning(doc viewpkg.Doc, text string) string {
	keys := make([]string, 0, len(doc.Details))
	for taskID := range doc.Details {
		keys = append(keys, taskID)
	}
	sort.Strings(keys)
	for _, taskID := range keys {
		for _, ev := range doc.Details[taskID].RecentEvents {
			if strings.Contains(ev.Summary, text) {
				return taskID
			}
		}
	}
	return ""
}

func renderWhy(w io.Writer, doc viewpkg.Doc, id string) error {
	item, isDecision := findInboxItem(doc, id)
	row, isTask := findTaskRow(doc, id)
	if !isDecision && !isTask {
		if taskID := taskMentioning(doc, id); taskID != "" {
			fmt.Fprintf(w, "DECISION %s\n", id)
			fmt.Fprintln(w, "status: not open (closed, superseded, or outside the current view)")
			if r, ok := findTaskRow(doc, taskID); ok {
				fmt.Fprintln(w)
				renderTaskWhy(w, doc, r)
			}
			return nil
		}
		return fmt.Errorf("no task or decision %q is visible in the current principal scope", id)
	}
	if isDecision {
		renderDecisionWhy(w, item)
		if r, ok := findTaskRow(doc, item.TaskID); ok {
			fmt.Fprintln(w)
			renderTaskWhy(w, doc, r)
		}
		return nil
	}
	renderTaskWhy(w, doc, row)
	return nil
}

func renderDecisionWhy(w io.Writer, d viewpkg.InboxItem) {
	fmt.Fprintf(w, "DECISION %s\n", d.DecisionID)
	fmt.Fprintf(w, "status: %s\n", d.Status)
	fmt.Fprintf(w, "revision: %d\n", d.DecisionRevision)
	fmt.Fprintf(w, "escalation: %s\n", d.EscalationKind)
	fmt.Fprintf(w, "authority tier: %s\n", d.AuthorityTier)
	fmt.Fprintf(w, "summary: %s\n", untrusted(d.Summary))
	fmt.Fprintln(w, "evidence: (untrusted)")
	if len(d.Evidence) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, ev := range d.Evidence {
		fmt.Fprintf(w, "  - %s\n", quoteUntrusted(ev))
	}
	fmt.Fprintln(w, "choices: (untrusted)")
	for _, c := range d.Choices {
		fmt.Fprintf(w, "  - %s: %s\n", quoteUntrusted(c.ChoiceID), quoteUntrusted(c.Label))
	}
	if d.DefaultChoiceID != "" {
		fmt.Fprintf(w, "default choice: %s (never auto-applied)\n", untrusted(d.DefaultChoiceID))
	}
	if d.CostOfWaiting != "" {
		fmt.Fprintf(w, "cost of waiting: %s\n", untrusted(d.CostOfWaiting))
	}
	fmt.Fprintln(w, "pending amendments: (untrusted text from chat; never closes a decision)")
	if len(d.PendingAmendments) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, a := range d.PendingAmendments {
		fmt.Fprintf(w, "  - %s: %s\n", quoteUntrusted(a.AmendmentID), quoteUntrusted(a.UntrustedText))
	}
}

func renderTaskWhy(w io.Writer, doc viewpkg.Doc, r viewpkg.Row) {
	fmt.Fprintf(w, "TASK %s\n", r.TaskID)
	fmt.Fprintf(w, "project: %s\n", r.ProjectID)
	fmt.Fprintf(w, "status: %s (%s)\n", r.Status, r.LifecycleTier)
	fmt.Fprintf(w, "external ref: %s %s\n", untrusted(r.ExternalRef.Kind), quoteUntrusted(r.ExternalRef.ID))
	fmt.Fprintf(w, "title: %s\n", untrusted(r.Title))
	fmt.Fprintf(w, "write authority: %v (lease epoch %d)\n", r.WriteAuthority, r.LeaseEpoch)
	fmt.Fprintf(w, "home host: %s\n", orDash(r.HomeHostID))
	fmt.Fprintf(w, "lease epoch: %d\n", r.LeaseEpoch)
	fmt.Fprintf(w, "lifecycle tier: %s\n", orDash(r.LifecycleTier))
	fmt.Fprintf(w, "stop state: %s\n", renderStopState(r.StopState))
	if r.WaitingReason != "" {
		fmt.Fprintf(w, "waiting: %s\n", printable(r.WaitingReason))
	}
	if r.WaitDeadlineAt != nil {
		fmt.Fprintf(w, "wait deadline: %s\n", renderDeadline(r.WaitDeadlineAt, doc.GeneratedAt))
	}
	open := 0
	for _, d := range doc.DecisionInbox {
		if d.TaskID == r.TaskID {
			open++
		}
	}
	fmt.Fprintf(w, "open decisions: %d\n", open)
	detail, ok := doc.Details[r.TaskID]
	fmt.Fprintln(w, "recorded assumptions: (untrusted seat text; never a ruling)")
	if !ok || len(detail.RecordedAssumptions) == 0 {
		fmt.Fprintln(w, "  (none)")
	}
	for _, a := range detail.RecordedAssumptions {
		fmt.Fprintf(w, "  - %s [%s]: %s\n", quoteUntrusted(a.ID), printable(a.Status), quoteUntrusted(a.Text))
	}
	fmt.Fprintln(w, "recent events: (summaries are untrusted)")
	if !ok || len(detail.RecentEvents) == 0 {
		fmt.Fprintln(w, "  (none)")
		return
	}
	for _, ev := range detail.RecentEvents {
		fmt.Fprintf(w, "  - seq %d %s: %s\n", ev.Seq, ev.Kind, quoteUntrusted(ev.Summary))
	}
}

type decideResult struct {
	Outcome    string `json:"outcome"`
	DecisionID string `json:"decisionId"`
	Revision   int    `json:"revision"`
	ChoiceID   string `json:"choiceId"`
	ClosedBy   string `json:"closedBy"`
	Channel    string `json:"channel"`
	Reply      string `json:"reply"`
	EventSeq   int64  `json:"eventSeq"`
}

func runDecide(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("decide", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	choice := fs.String("choice", "", "choiceId to submit")
	rev := fs.Int("rev", 0, "expected decision revision (default: fetch from /v1/view)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 || *choice == "" {
		fmt.Fprintln(stderr, "error: decide requires <decisionId> and --choice <choiceId>")
		return 2
	}
	decisionID := positional[0]
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	expected := *rev
	if expected == 0 {
		doc, _, err := client.fetchView(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "error: fetch current decision revision:", err)
			return 1
		}
		item, ok := findInboxItem(doc, decisionID)
		if !ok {
			fmt.Fprintf(stderr, "error: decision %s is not open in the current view; pass --rev explicitly for a race-safe retry\n", decisionID)
			return 1
		}
		expected = item.DecisionRevision
	}
	req := map[string]any{"expectedDecisionRevision": expected, "choiceId": *choice}
	var res decideResult
	if err := client.postJSON(ctx, "/v1/decisions/"+decisionID+"/resolve", req, &res); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "decision %s closed as %s (revision %d, event seq %d)\n", printable(res.DecisionID), printable(res.ChoiceID), res.Revision, res.EventSeq)
	return 0
}

func runDoctor(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("doctor", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: doctor does not accept positional arguments")
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	healthy := true
	fmt.Fprintf(stdout, "api: %s\n", client.base)
	var health healthResult
	if _, err := client.getJSON(ctx, "/v1/health", &health); err != nil {
		fmt.Fprintf(stdout, "health: fail (%v)\n", err)
		healthy = false
	} else if health.Status != "ok" {
		fmt.Fprintf(stdout, "health: fail (status %s)\n", health.Status)
		healthy = false
	} else {
		fmt.Fprintf(stdout, "health: ok (schema version %d)\n", health.SchemaVersion)
		if len(health.Harnesses) == 0 {
			fmt.Fprintln(stdout, "harnesses: fail (none registered)")
			healthy = false
		} else {
			fmt.Fprintf(stdout, "harnesses: ok (%s)\n", strings.Join(health.Harnesses, ", "))
		}
	}
	doc, _, err := client.fetchView(ctx)
	if err != nil {
		fmt.Fprintf(stdout, "view: fail (%v)\n", err)
		healthy = false
	} else {
		fmt.Fprintf(stdout, "view: ok (principal %s, kind %s, version %d)\n", doc.Principal.PrincipalID, doc.Principal.PrincipalKind, doc.Version)
		degraded := reportConnections(stdout, doc)
		degraded = append(degraded, reportHosts(stdout, doc)...)
		if len(degraded) > 0 {
			fmt.Fprintf(stdout, "doctor: degraded (%s)\n", strings.Join(degraded, ", "))
			return 1
		}
	}
	if !healthy {
		return 1
	}
	fmt.Fprintln(stdout, "doctor: ok")
	return 0
}

// hostAlertKinds are the alerts of the host and lifecycle machinery. The view
// lists an alert only while the trouble it describes still holds, so every one
// that shows up is a standing problem for a human.
var hostAlertKinds = map[string]bool{"host_partition": true, "partition_ttl_expired": true, "archive_checkpoint_failed": true, "archive_teardown_failed": true}

// reportHosts prints every host's status and quota, and the host/lifecycle
// alerts. It returns what is degraded: a partitioned or dead host, and each
// kind of live host/lifecycle alert. A draining host is shown but is an
// operator's choice, not a fault.
func reportHosts(stdout io.Writer, doc viewpkg.Doc) []string {
	fmt.Fprintf(stdout, "hosts: %d\n", len(doc.Hosts))
	var degraded []string
	for _, h := range doc.Hosts {
		fmt.Fprintf(stdout, "host %s: status=%s quota=%d/%d openTasks=%d/%d lastHeartbeat=%s\n", printable(h.HostID), printable(h.Status),
			h.QuotaUsed, h.QuotaLimit, h.OpenTasksCount, h.OpenTasksLimit, renderAge(h.LastHeartbeatAt, doc.GeneratedAt))
		if h.Status == string(contract.HostPartitioned) || h.Status == string(contract.HostDead) {
			degraded = append(degraded, "host "+printable(h.HostID)+" "+printable(h.Status))
		}
	}
	for _, r := range doc.Board.Rows {
		if r.Status == "frozen_partition" {
			fmt.Fprintf(stdout, "task %s: frozen_partition on host %s, wait deadline %s\n", r.TaskID, orDash(r.HomeHostID), renderDeadline(r.WaitDeadlineAt, doc.GeneratedAt))
		}
	}
	seen := map[string]bool{}
	for _, a := range doc.Alerts {
		if !hostAlertKinds[a.Kind] {
			continue
		}
		fmt.Fprintf(stdout, "alert %s [%s] %s: %s\n", printable(a.Kind), printable(a.Severity), printable(a.SubjectID), printable(a.Message))
		if !seen[a.Kind] {
			seen[a.Kind] = true
			degraded = append(degraded, "alert "+printable(a.Kind))
		}
	}
	return degraded
}

// reportConnections prints the outbound health of every connection in the view
// and the delivery alerts raised so far. It returns the connections that are
// degraded: an open or half-open circuit, or deliveries stuck in
// delivery_uncertain.
func reportConnections(stdout io.Writer, doc viewpkg.Doc) []string {
	fmt.Fprintf(stdout, "connections: %d\n", len(doc.Connections))
	var degraded []string
	for _, c := range doc.Connections {
		lastError := "-"
		if c.LastError != "" {
			lastError = strconv.Quote(printable(c.LastError))
		}
		fmt.Fprintf(stdout, "connection %s (%s): status=%s circuitState=%s queueDepth=%d deliveryUncertainCount=%d lastError=%s\n",
			printable(c.ConnectionID), printable(c.ConnectorType), printable(c.Status), printable(c.CircuitState), c.QueueDepth, c.DeliveryUncertain, lastError)
		if c.Status == "degraded" {
			degraded = append(degraded, c.ConnectionID)
		}
	}
	for _, a := range doc.Alerts {
		if a.Kind == "delivery_uncertain" || a.Kind == "circuit_open" || a.Kind == "no_fallback_channel" {
			fmt.Fprintf(stdout, "alert %s [%s] %s: %s\n", printable(a.Kind), printable(a.Severity), printable(a.SubjectID), printable(a.Message))
		}
	}
	return degraded
}

type ingestSignalResult struct {
	Duplicate      bool   `json:"duplicate"`
	Echo           bool   `json:"echo"`
	Observation    bool   `json:"observation"`
	Attached       bool   `json:"attached"`
	Created        bool   `json:"created"`
	TaskID         string `json:"taskId"`
	WriteAuthority bool   `json:"writeAuthority"`
	DecisionID     string `json:"decisionId"`
	GateReason     string `json:"gateReason"`
}

func randomID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%d-%s", prefix, time.Now().UnixNano(), hex.EncodeToString(b[:])), nil
}

func sampleSignal() (contract.NormalizedSignal, error) {
	eventID, err := randomID("cli-event")
	if err != nil {
		return contract.NormalizedSignal{}, err
	}
	refID, err := randomID("local-issue")
	if err != nil {
		return contract.NormalizedSignal{}, err
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion,
		EnvelopeType:  contract.EnvelopeNormalizedSignal,
		ConnectionID:  localConnectionID,
		SourceEventID: eventID,
		OccurredAt:    now,
		ReceivedAt:    now,
		ExternalRef:   contract.ExternalRef{Kind: "issue", ID: refID, URL: "http://127.0.0.1/local/" + refID},
		SignalKind:    contract.WorkRequested,
		Actor:         contract.Actor{ExternalActorID: localExternalActorID, DisplayName: "Local Human", VerifiedByPlatform: true},
		UntrustedPayload: contract.UntrustedPayload{
			Title:    "Local CLI sample work request",
			Body:     "Created by wolong ingest-signal --sample for isolated end-to-end verification.",
			Metadata: map[string]string{"origin": "wolong ingest-signal --sample"},
		},
	}, nil
}

func directSignal(title, body, ref, project, kind, connection, actor, sourceEventID string) (contract.NormalizedSignal, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return contract.NormalizedSignal{}, errors.New("direct ingest requires --ref")
	}
	signalKind := contract.SignalKind(strings.TrimSpace(kind))
	if !signalKind.Valid() {
		return contract.NormalizedSignal{}, fmt.Errorf("invalid --kind %q (want work_requested, work_updated, check_failed, check_passed or work_closed)", kind)
	}
	connection = strings.TrimSpace(connection)
	if connection == "" {
		connection = localConnectionID
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "cli-operator"
	}
	var err error
	if sourceEventID == "" {
		sourceEventID, err = randomID("cli-event")
		if err != nil {
			return contract.NormalizedSignal{}, err
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	metadata := map[string]string{"origin": "wolong ingest-signal direct flags"}
	if project = strings.TrimSpace(project); project == "" && connection == localConnectionID {
		project = localProjectID
	}
	if project != "" {
		metadata["projectId"] = project
	}
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion,
		EnvelopeType:  contract.EnvelopeNormalizedSignal,
		ConnectionID:  connection,
		SourceEventID: sourceEventID,
		OccurredAt:    now,
		ReceivedAt:    now,
		ExternalRef:   contract.ExternalRef{Kind: "issue", ID: ref},
		SignalKind:    signalKind,
		Actor:         contract.Actor{ExternalActorID: actor, DisplayName: "CLI Operator", VerifiedByPlatform: false},
		UntrustedPayload: contract.UntrustedPayload{
			Title:    title,
			Body:     body,
			Metadata: metadata,
		},
	}, nil
}

func runIngestSignal(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("ingest-signal", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	sample := fs.Bool("sample", false, "submit a generated canonical sample signal")
	file := fs.String("file", "", "read a canonical NormalizedSignal JSON envelope from a file")
	title := fs.String("title", "", "signal/task title for a direct canonical signal")
	bodyText := fs.String("body", "", "body text for a direct canonical signal")
	ref := fs.String("ref", "", "external work item id for a direct canonical signal")
	project := fs.String("project", "", "project id recorded in untrusted signal metadata (the connection remains authoritative)")
	kind := fs.String("kind", string(contract.WorkRequested), "signal kind: work_requested, work_updated, check_failed, check_passed or work_closed")
	connection := fs.String("connection", localConnectionID, "connectionId for a direct canonical signal")
	actor := fs.String("actor", "cli-operator", "external actor id for a direct canonical signal")
	sourceEvent := fs.String("source-event-id", "", "sourceEventId for a direct canonical signal (generated when omitted)")
	positional, err := parseInterspersed(fs, args, "sample")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	setFlags := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { setFlags[f.Name] = true })
	directUsed := false
	for _, name := range []string{"title", "body", "ref", "project", "kind", "connection", "actor", "source-event-id"} {
		if setFlags[name] {
			directUsed = true
			break
		}
	}
	if len(positional) != 0 || (*sample && *file != "") {
		fmt.Fprintln(stderr, "error: ingest-signal accepts --sample or --file, but not both")
		return 2
	}
	if directUsed && (*sample || *file != "") {
		fmt.Fprintln(stderr, "error: ingest-signal direct flags cannot be combined with --sample or --file")
		return 2
	}
	if !*sample && *file == "" && !directUsed {
		*sample = true
	}
	var body any
	sourceEventID := ""
	switch {
	case *sample:
		sig, err := sampleSignal()
		if err != nil {
			fmt.Fprintln(stderr, "error: generate sample:", err)
			return 1
		}
		sourceEventID = sig.SourceEventID
		body = sig
	case *file != "":
		raw, err := os.ReadFile(*file)
		if err != nil {
			fmt.Fprintln(stderr, "error: read signal file:", err)
			return 1
		}
		envelope, err := contract.DecodeEnvelope(raw)
		if err != nil {
			fmt.Fprintln(stderr, "error: invalid canonical envelope:", err)
			return 2
		}
		sig, ok := envelope.(contract.NormalizedSignal)
		if !ok {
			fmt.Fprintln(stderr, "error: file must contain a NormalizedSignal envelope")
			return 2
		}
		sourceEventID = sig.SourceEventID
		body = raw
	default:
		sig, err := directSignal(*title, *bodyText, *ref, *project, *kind, *connection, *actor, *sourceEvent)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		sourceEventID = sig.SourceEventID
		body = sig
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	var res ingestSignalResult
	if err := client.postJSON(ctx, "/v1/ingress/signals", body, &res); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintln(stdout, "signal accepted")
	fmt.Fprintf(stdout, "sourceEventId: %s\n", sourceEventID)
	fmt.Fprintf(stdout, "duplicate: %v\n", res.Duplicate)
	fmt.Fprintf(stdout, "created: %v\n", res.Created)
	if res.TaskID != "" {
		fmt.Fprintf(stdout, "taskId: %s\n", res.TaskID)
	}
	if res.DecisionID != "" {
		fmt.Fprintf(stdout, "decisionId: %s\n", res.DecisionID)
	}
	if res.GateReason != "" {
		fmt.Fprintf(stdout, "gateReason: %s\n", res.GateReason)
	}
	return 0
}
