// Package beads implements the decoupled bidirectional connector adapter for
// the beads issue tracker. It talks to beads only through the bd CLI in a
// configured working directory; it never imports or calls Core.
package beads

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/contract"
)

const (
	defaultBdPath = "bd"
	defaultActor  = "wolong"
	bdWaitDelay   = 2 * time.Second

	statusCardMetadataKey = "wolong_status_card"
)

var deliveryKeyRE = regexp.MustCompile(`\[wolong:deliveryKey=([^\]\s]+)\]`)

// Config configures one beads connection. Dir is the working directory of the
// beads database; BdPath is the bd executable (resolved by exec, never through
// a shell). SeedBaseline makes the first poll establish the current backlog as
// the baseline without emitting it.
type Config struct {
	BdPath           string
	Dir              string
	ConnectionID     string
	ProjectID        string
	ExternalTenantID string
	Actor            string
	LabelFilter      string
	SeedBaseline     bool
}

// Adapter is a beads connector.Adapter and connector.Poller.
type Adapter struct {
	cfg Config
}

// New validates cfg and builds an Adapter.
func New(cfg Config) (*Adapter, error) {
	if cfg.BdPath == "" {
		cfg.BdPath = defaultBdPath
	}
	if cfg.Actor == "" {
		cfg.Actor = defaultActor
	}
	if cfg.ConnectionID == "" {
		return nil, errors.New("beads: ConnectionID is required")
	}
	return &Adapter{cfg: cfg}, nil
}

// Manifest implements connector.Adapter.
func (a *Adapter) Manifest() connector.Manifest {
	return connector.Manifest{
		CapabilityManifest: contract.CapabilityManifest{
			SchemaVersion: contract.SchemaVersion,
			ConnectorType: "beads",
			Inbound:       []string{contract.EnvelopeNormalizedSignal},
			Outbound:      []string{contract.IntentDecisionDelivery, contract.IntentExternalWriteback},
			WritebackActions: []contract.WritebackAction{
				contract.ActionPostComment,
				contract.ActionUpsertStatusCard,
				contract.ActionTransitionState,
				contract.ActionAttachArtifact,
			},
		},
		IdempotentActions: []contract.WritebackAction{contract.ActionUpsertStatusCard},
		ReconcilableActions: []contract.WritebackAction{
			contract.ActionPostComment,
			contract.ActionUpsertStatusCard,
			contract.ActionTransitionState,
			contract.ActionAttachArtifact,
		},
	}
}

var _ connector.Adapter = (*Adapter)(nil)
var _ connector.Poller = (*Adapter)(nil)

// ---- bd process execution ----------------------------------------------------

type bdCommandError struct {
	args   []string
	err    error
	stderr string
}

func (e *bdCommandError) Error() string {
	op := strings.Join(e.args, " ")
	if len(op) > 160 {
		op = op[:160] + "..."
	}
	if e.stderr != "" {
		return fmt.Sprintf("bd %s failed: %v: %s", op, e.err, e.stderr)
	}
	return fmt.Sprintf("bd %s failed: %v", op, e.err)
}

func (e *bdCommandError) Unwrap() error { return e.err }

// runBd executes bd without a shell. CommandContext's default cancellation
// kills only the bd process; WaitDelay is set explicitly and no process-tree
// kill is used, so a bd child such as an external Dolt server is never killed
// when a query times out.
func (a *Adapter) runBd(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, a.cfg.BdPath, args...)
	cmd.Dir = a.cfg.Dir
	cmd.WaitDelay = bdWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 240 {
			msg = msg[:240] + "..."
		}
		return stdout.Bytes(), &bdCommandError{args: append([]string(nil), args...), err: err, stderr: msg}
	}
	return stdout.Bytes(), nil
}

func permanentCommandFailure(err error) bool {
	var be *bdCommandError
	if !errors.As(err, &be) {
		return false
	}
	msg := strings.ToLower(be.stderr)
	return strings.Contains(msg, "not found") || strings.Contains(msg, "no such issue") || strings.Contains(msg, "unknown issue")
}

func deliveryError(err error) (connector.DeliveryOutcome, error) {
	if permanentCommandFailure(err) {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: err.Error()}, nil
	}
	return connector.DeliveryOutcome{}, err
}

func decodeJSONList[T any](raw []byte, keys ...string) ([]T, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("empty JSON output")
	}
	if trimmed[0] == '[' {
		var out []T
		if err := json.Unmarshal(trimmed, &out); err != nil {
			return nil, err
		}
		return out, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil {
		return nil, err
	}
	for _, key := range append([]string{"items"}, keys...) {
		if rawItems, ok := obj[key]; ok {
			var out []T
			if string(bytes.TrimSpace(rawItems)) == "null" {
				return []T{}, nil
			}
			if err := json.Unmarshal(rawItems, &out); err != nil {
				return nil, err
			}
			return out, nil
		}
	}
	return nil, fmt.Errorf("JSON object has no items array (keys tried: %s)", strings.Join(append([]string{"items"}, keys...), ", "))
}

func decodeJSONOne[T any](raw []byte) (T, error) {
	var zero T
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return zero, errors.New("empty JSON output")
	}
	if trimmed[0] == '[' {
		var list []T
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return zero, err
		}
		if len(list) != 1 {
			return zero, fmt.Errorf("want one JSON object, got %d", len(list))
		}
		return list[0], nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err == nil {
		if rawItems, ok := obj["items"]; ok {
			var list []T
			if err := json.Unmarshal(rawItems, &list); err == nil {
				if len(list) != 1 {
					return zero, fmt.Errorf("want one JSON object, got %d", len(list))
				}
				return list[0], nil
			}
		}
	}
	var out T
	if err := json.Unmarshal(trimmed, &out); err != nil {
		return zero, err
	}
	return out, nil
}

// ---- beads wire shapes --------------------------------------------------------

type bdIssue struct {
	ID          string          `json:"id"`
	Title       string          `json:"title"`
	Description string          `json:"description"`
	Notes       string          `json:"notes"`
	Status      string          `json:"status"`
	IssueType   string          `json:"issue_type"`
	CreatedBy   string          `json:"created_by"`
	Owner       string          `json:"owner"`
	Assignee    string          `json:"assignee"`
	Actor       string          `json:"actor"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
	Labels      []string        `json:"labels"`
	ExternalRef *string         `json:"external_ref"`
	Metadata    json.RawMessage `json:"metadata"`
}

type bdComment struct {
	ID        string    `json:"id"`
	IssueID   string    `json:"issue_id"`
	Author    string    `json:"author"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"created_at"`
}

type snapshotIssue struct {
	issue    bdIssue
	comments []bdComment
}

type snapshot struct {
	issues map[string]snapshotIssue
}

func (a *Adapter) listIssues(ctx context.Context, applyLabelFilter bool) ([]bdIssue, error) {
	args := []string{"list", "--all", "--flat", "--limit", "0", "--json"}
	if applyLabelFilter && a.cfg.LabelFilter != "" {
		for _, label := range strings.Split(a.cfg.LabelFilter, ",") {
			if label = strings.TrimSpace(label); label != "" {
				args = append(args, "--label", label)
			}
		}
	}
	raw, err := a.runBd(ctx, args...)
	if err != nil {
		return nil, err
	}
	issues, err := decodeJSONList[bdIssue](raw, "issues")
	if err != nil {
		return nil, fmt.Errorf("decode bd list output: %w", err)
	}
	return issues, nil
}

func (a *Adapter) comments(ctx context.Context, issueID string) ([]bdComment, error) {
	raw, err := a.runBd(ctx, "comments", issueID, "--json")
	if err != nil {
		return nil, err
	}
	comments, err := decodeJSONList[bdComment](raw, "comments")
	if err != nil {
		return nil, fmt.Errorf("decode bd comments output for %s: %w", issueID, err)
	}
	return comments, nil
}

func (a *Adapter) fetchSnapshot(ctx context.Context, applyLabelFilter bool) (snapshot, error) {
	issues, err := a.listIssues(ctx, applyLabelFilter)
	if err != nil {
		return snapshot{}, err
	}
	out := snapshot{issues: map[string]snapshotIssue{}}
	for _, issue := range issues {
		if issue.ID == "" {
			return snapshot{}, errors.New("bd list returned an issue without id")
		}
		comments, err := a.comments(ctx, issue.ID)
		if err != nil {
			return snapshot{}, err
		}
		out.issues[issue.ID] = snapshotIssue{issue: issue, comments: comments}
	}
	return out, nil
}

// ---- Inbound polling ------------------------------------------------------------

type cursorIssue struct {
	UpdatedAt string   `json:"u"`
	Comments  []string `json:"c"`
}

type cursorState struct {
	Version int                    `json:"v"`
	Issues  map[string]cursorIssue `json:"issues"`
}

func timeKey(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func makeCursor(s snapshot) (string, error) {
	cur := cursorState{Version: 1, Issues: map[string]cursorIssue{}}
	for id, item := range s.issues {
		comments := make([]string, 0, len(item.comments))
		for _, c := range item.comments {
			if c.ID != "" {
				comments = append(comments, c.ID)
			}
		}
		sort.Strings(comments)
		cur.Issues[id] = cursorIssue{UpdatedAt: timeKey(item.issue.UpdatedAt), Comments: comments}
	}
	raw, err := json.Marshal(cur)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func decodeCursor(cursor string) (cursorState, error) {
	if cursor == "" {
		return cursorState{Version: 1, Issues: map[string]cursorIssue{}}, nil
	}
	var cur cursorState
	if err := json.Unmarshal([]byte(cursor), &cur); err != nil {
		return cursorState{}, fmt.Errorf("beads: invalid poll cursor: %w", err)
	}
	if cur.Version != 1 {
		return cursorState{}, fmt.Errorf("beads: unsupported poll cursor version %d", cur.Version)
	}
	if cur.Issues == nil {
		cur.Issues = map[string]cursorIssue{}
	}
	return cur, nil
}

func extractDeliveryKey(text string) string {
	m := deliveryKeyRE.FindStringSubmatch(text)
	if len(m) == 2 {
		return m[1]
	}
	return ""
}

func deliveryMarker(deliveryKey string) string {
	return "[wolong:deliveryKey=" + deliveryKey + "]"
}

func isSelfBot(author, self string) bool { return author != "" && author == self }

func actor(externalID, self string) contract.Actor {
	return contract.Actor{ExternalActorID: externalID, DisplayName: externalID, VerifiedByPlatform: false, IsSelfBot: isSelfBot(externalID, self)}
}

func issueAuthor(issue bdIssue) string {
	for _, candidate := range []string{issue.Actor, issue.CreatedBy, issue.Owner, issue.Assignee} {
		if strings.TrimSpace(candidate) != "" {
			return candidate
		}
	}
	return ""
}

func externalURL(issue bdIssue) string {
	if issue.ExternalRef != nil && (strings.HasPrefix(*issue.ExternalRef, "https://") || strings.HasPrefix(*issue.ExternalRef, "http://")) {
		return *issue.ExternalRef
	}
	return ""
}

func issueBody(issue bdIssue) string {
	if strings.TrimSpace(issue.Notes) == "" {
		return issue.Description
	}
	if strings.TrimSpace(issue.Description) == "" {
		return issue.Notes
	}
	return issue.Description + "\n\nNotes:\n" + issue.Notes
}

func issueSignalKind(issue bdIssue, firstSeen bool) contract.SignalKind {
	if strings.EqualFold(issue.Status, "closed") {
		return contract.WorkClosed
	}
	if firstSeen {
		return contract.WorkRequested
	}
	return contract.WorkUpdated
}

func issueMetadata(issue bdIssue) map[string]string {
	md := map[string]string{}
	if issue.Status != "" {
		md["bdStatus"] = issue.Status
	}
	if issue.IssueType != "" {
		md["bdIssueType"] = issue.IssueType
	}
	if len(issue.Labels) > 0 {
		labels := append([]string(nil), issue.Labels...)
		sort.Strings(labels)
		md["bdLabels"] = strings.Join(labels, ",")
	}
	if len(md) == 0 {
		return nil
	}
	return md
}

func (a *Adapter) signalForIssue(issue bdIssue, firstSeen bool, received time.Time) contract.NormalizedSignal {
	occurred := issue.UpdatedAt
	if occurred.IsZero() {
		occurred = issue.CreatedAt
	}
	body := issueBody(issue)
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion, EnvelopeType: contract.EnvelopeNormalizedSignal, ConnectionID: a.cfg.ConnectionID,
		SourceEventID:     fmt.Sprintf("bd:%s:issue:%s", issue.ID, timeKey(occurred)),
		OriginDeliveryKey: extractDeliveryKey(body),
		OccurredAt:        timeKey(occurred), ReceivedAt: timeKey(received),
		ExternalRef: contract.ExternalRef{Kind: "issue", ID: issue.ID, URL: externalURL(issue)},
		SignalKind:  issueSignalKind(issue, firstSeen),
		Actor:       actor(issueAuthor(issue), a.cfg.Actor),
		UntrustedPayload: contract.UntrustedPayload{
			Title: issue.Title, Body: body, Metadata: issueMetadata(issue),
		},
	}
}

func (a *Adapter) signalForComment(issue bdIssue, c bdComment, received time.Time) contract.NormalizedSignal {
	issueRef := contract.ParentRef{Kind: "issue", ID: issue.ID}
	return contract.NormalizedSignal{
		SchemaVersion: contract.SchemaVersion, EnvelopeType: contract.EnvelopeNormalizedSignal, ConnectionID: a.cfg.ConnectionID,
		SourceEventID:     fmt.Sprintf("bd:%s:comment:%s", issue.ID, c.ID),
		ExternalMessageID: c.ID,
		OriginDeliveryKey: extractDeliveryKey(c.Text),
		OccurredAt:        timeKey(c.CreatedAt), ReceivedAt: timeKey(received),
		ExternalRef: contract.ExternalRef{Kind: "comment", ID: c.ID, ParentRef: &issueRef},
		SignalKind:  contract.WorkUpdated,
		Actor:       actor(c.Author, a.cfg.Actor),
		UntrustedPayload: contract.UntrustedPayload{
			Title: "Comment on " + issue.ID, Body: c.Text,
		},
	}
}

// Poll implements connector.Poller. The cursor is a compact JSON snapshot of
// issue update timestamps and comment IDs. A restarted worker with an empty
// cursor re-emits the current backlog (unless SeedBaseline is configured), and
// Core's sourceEventId dedup makes that replay safe.
func (a *Adapter) Poll(ctx context.Context, cursor string) ([]contract.NormalizedSignal, string, error) {
	snap, err := a.fetchSnapshot(ctx, true)
	if err != nil {
		return nil, cursor, err
	}
	next, err := makeCursor(snap)
	if err != nil {
		return nil, cursor, err
	}
	if cursor == "" && a.cfg.SeedBaseline {
		return []contract.NormalizedSignal{}, next, nil
	}
	prev, err := decodeCursor(cursor)
	if err != nil {
		return nil, cursor, err
	}
	received := time.Now().UTC()
	signals := []contract.NormalizedSignal{}
	ids := make([]string, 0, len(snap.issues))
	for id := range snap.issues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		item := snap.issues[id]
		old, existed := prev.Issues[id]
		updated := timeKey(item.issue.UpdatedAt)
		if !existed || old.UpdatedAt != updated {
			signals = append(signals, a.signalForIssue(item.issue, !existed, received))
		}
		seen := map[string]bool{}
		if existed {
			for _, commentID := range old.Comments {
				seen[commentID] = true
			}
		}
		comments := append([]bdComment(nil), item.comments...)
		sort.Slice(comments, func(i, j int) bool {
			if comments[i].CreatedAt.Equal(comments[j].CreatedAt) {
				return comments[i].ID < comments[j].ID
			}
			return comments[i].CreatedAt.Before(comments[j].CreatedAt)
		})
		for _, c := range comments {
			if c.ID == "" {
				return nil, cursor, fmt.Errorf("bd comments for %s returned a comment without id", id)
			}
			if !existed || !seen[c.ID] {
				signals = append(signals, a.signalForComment(item.issue, c, received))
			}
		}
	}
	return signals, next, nil
}

// ---- Outbound delivery ----------------------------------------------------------

func validMarkerKey(key string) bool {
	return key != "" && !strings.ContainsAny(key, "] \t\r\n")
}

func renderDecision(d contract.DecisionDelivery) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Wolong decision `%s` revision %d\n\n%s", d.DecisionID, d.DecisionRevision, d.Summary)
	if len(d.Evidence) > 0 {
		b.WriteString("\n\nEvidence:\n")
		for _, ev := range d.Evidence {
			fmt.Fprintf(&b, "- %s\n", ev)
		}
	}
	if len(d.Choices) > 0 {
		b.WriteString("\nChoices:\n")
		for _, choice := range d.Choices {
			fmt.Fprintf(&b, "- `%s`: %s\n", choice.ChoiceID, choice.Label)
		}
	}
	if d.PortalURL != "" {
		fmt.Fprintf(&b, "\nPortal: %s\n", d.PortalURL)
	}
	fmt.Fprintf(&b, "\n%s\n", deliveryMarker(d.DeliveryKey))
	return b.String()
}

func renderWriteback(w contract.ExternalWriteback) string {
	var b strings.Builder
	if w.Payload.Headline != "" {
		fmt.Fprintf(&b, "## %s\n\n", w.Payload.Headline)
	}
	if w.Payload.BodyMarkdown != "" {
		b.WriteString(w.Payload.BodyMarkdown)
		b.WriteString("\n")
	}
	if len(w.Payload.Artifacts) > 0 {
		b.WriteString("\nArtifacts:\n")
		for _, artifact := range w.Payload.Artifacts {
			fmt.Fprintf(&b, "- [%s](%s)\n", artifact.Label, artifact.URL)
		}
	}
	fmt.Fprintf(&b, "\n%s\n", deliveryMarker(w.DeliveryKey))
	return b.String()
}

func (a *Adapter) addComment(ctx context.Context, issueID, text string) (connector.DeliveryOutcome, error) {
	raw, err := a.runBd(ctx, "comments", "add", issueID, text, "--author", a.cfg.Actor, "--json")
	if err != nil {
		return deliveryError(err)
	}
	comment, err := decodeJSONOne[bdComment](raw)
	if err != nil {
		return connector.DeliveryOutcome{}, fmt.Errorf("bd comments add succeeded but its output could not be decoded; the comment may have landed: %w", err)
	}
	if comment.ID == "" {
		return connector.DeliveryOutcome{}, errors.New("bd comments add succeeded without a comment id; the comment may have landed")
	}
	return connector.DeliveryOutcome{Status: contract.DeliveryDelivered, ExternalMessageID: comment.ID, ExternalThreadID: issueID}, nil
}

func (a *Adapter) decisionIssue(d contract.DecisionDelivery) string {
	if d.Target != nil {
		if d.Target.ThreadID != "" {
			return d.Target.ThreadID
		}
		if d.Target.ChannelID != "" {
			return d.Target.ChannelID
		}
	}
	return a.cfg.ExternalTenantID
}

// DeliverDecision implements connector.Adapter. In beads the actionable
// surface is an issue comment; Target.ThreadID is preferred as the issue id,
// then Target.ChannelID, then the connection's configured external tenant.
func (a *Adapter) DeliverDecision(ctx context.Context, d contract.DecisionDelivery) (connector.DeliveryOutcome, error) {
	if !validMarkerKey(d.DeliveryKey) {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "deliveryKey cannot be embedded in a wolong marker"}, nil
	}
	issueID := a.decisionIssue(d)
	if issueID == "" {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "decision delivery has no target beads issue"}, nil
	}
	return a.addComment(ctx, issueID, renderDecision(d))
}

func beadsStatus(canonical string) (string, bool) {
	switch canonical {
	case "active":
		return "in_progress", true
	case "waiting":
		return "open", true
	case "needs_decision", "blocked":
		return "blocked", true
	case "frozen":
		return "deferred", true
	case "done":
		return "closed", true
	case "open", "in_progress", "deferred", "closed":
		return canonical, true
	}
	return "", false
}

func deliveryHash(key string) string {
	sum := sha256.Sum256([]byte(key))
	return fmt.Sprintf("%x", sum[:8])
}

func (a *Adapter) writeStatusCard(ctx context.Context, w contract.ExternalWriteback) (connector.DeliveryOutcome, error) {
	card := map[string]any{
		"canonicalState": w.Payload.CanonicalState,
		"headline":       w.Payload.Headline,
		"bodyMarkdown":   w.Payload.BodyMarkdown,
		"artifacts":      w.Payload.Artifacts,
		"marker":         deliveryMarker(w.DeliveryKey),
	}
	rawCard, err := json.Marshal(card)
	if err != nil {
		return connector.DeliveryOutcome{}, err
	}
	_, err = a.runBd(ctx, "update", w.ExternalRef.ID, "--set-metadata", statusCardMetadataKey+"="+string(rawCard), "--json")
	if err != nil {
		return deliveryError(err)
	}
	return connector.DeliveryOutcome{Status: contract.DeliveryDelivered, ExternalMessageID: "bd:" + w.ExternalRef.ID + ":status-card", ExternalThreadID: w.ExternalRef.ID}, nil
}

func (a *Adapter) writeTransition(ctx context.Context, w contract.ExternalWriteback) (connector.DeliveryOutcome, error) {
	status, ok := beadsStatus(w.Payload.CanonicalState)
	if !ok {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: fmt.Sprintf("canonical state %q has no beads status mapping", w.Payload.CanonicalState)}, nil
	}
	hash := deliveryHash(w.DeliveryKey)
	metadataValue := fmt.Sprintf(`%s {"canonicalState":%q,"headline":%q}`, deliveryMarker(w.DeliveryKey), w.Payload.CanonicalState, w.Payload.Headline)
	_, err := a.runBd(ctx, "update", w.ExternalRef.ID, "--status", status, "--set-metadata", "wolong_delivery_"+hash+"="+metadataValue, "--json")
	if err != nil {
		return deliveryError(err)
	}
	return connector.DeliveryOutcome{Status: contract.DeliveryDelivered, ExternalMessageID: "bd:" + w.ExternalRef.ID + ":transition:" + hash, ExternalThreadID: w.ExternalRef.ID}, nil
}

// Writeback implements connector.Adapter. Comments and artifacts are comments
// with a marker; a status card is the deterministic wolong_status_card metadata
// value (a true upsert); a transition updates the beads status and records its
// marker in a delivery-keyed metadata entry for reconcile.
func (a *Adapter) Writeback(ctx context.Context, w contract.ExternalWriteback) (connector.DeliveryOutcome, error) {
	if !validMarkerKey(w.DeliveryKey) {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "deliveryKey cannot be embedded in a wolong marker"}, nil
	}
	if w.ExternalRef.ID == "" {
		return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "writeback externalRef.id is empty"}, nil
	}
	switch w.Action {
	case contract.ActionPostComment, contract.ActionAttachArtifact:
		return a.addComment(ctx, w.ExternalRef.ID, renderWriteback(w))
	case contract.ActionUpsertStatusCard:
		return a.writeStatusCard(ctx, w)
	case contract.ActionTransitionState:
		return a.writeTransition(ctx, w)
	}
	return connector.DeliveryOutcome{Status: contract.DeliveryPermanentError, Error: "beads does not support writeback action " + string(w.Action)}, nil
}

// ---- Reconcile ------------------------------------------------------------------

func markerInText(key string, text string) bool {
	return strings.Contains(text, deliveryMarker(key))
}

// Reconcile implements connector.Adapter. It scans every issue body/metadata
// and every comment for the exact marker of deliveryKey. The scan deliberately
// ignores LabelFilter: an outbound target need not be part of the inbound work
// filter.
func (a *Adapter) Reconcile(ctx context.Context, deliveryKey string) (connector.ReconcileResult, error) {
	if !validMarkerKey(deliveryKey) {
		return connector.ReconcileResult{}, fmt.Errorf("beads: invalid deliveryKey %q", deliveryKey)
	}
	snap, err := a.fetchSnapshot(ctx, false)
	if err != nil {
		return connector.ReconcileResult{}, err
	}
	ids := make([]string, 0, len(snap.issues))
	for id := range snap.issues {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		item := snap.issues[id]
		for _, c := range item.comments {
			if markerInText(deliveryKey, c.Text) {
				return connector.ReconcileResult{Landed: true, ExternalMessageID: c.ID, ExternalThreadID: id}, nil
			}
		}
		issueText := strings.Join([]string{item.issue.Title, item.issue.Description, item.issue.Notes, string(item.issue.Metadata)}, "\n")
		if markerInText(deliveryKey, issueText) {
			return connector.ReconcileResult{Landed: true, ExternalMessageID: "bd:" + id + ":issue", ExternalThreadID: id}, nil
		}
	}
	return connector.ReconcileResult{Landed: false}, nil
}
