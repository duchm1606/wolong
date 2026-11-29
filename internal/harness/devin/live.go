package devin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
)

// protocolVersion is the ACP major version this client speaks.
const protocolVersion = 1

// ErrReadOnlyViolation is the error of a read-only seat whose agent switched
// itself out of the read-only session mode mid-session. The agent's process
// tree has been killed by the time it is reported.
var ErrReadOnlyViolation = errors.New("read-only enforcement violated")

// DefaultArgs starts an ACP server on stdio whose agent executes in the same
// process (`--process-model in-process`) instead of in a shared background
// daemon, keeping every seat inside its own PID and KillTree boundary.
var DefaultArgs = []string{"acp", "--process-model", "in-process"}

// LiveConfig configures the opt-in live Devin driver. The zero value runs
// `devin acp` from PATH but claims no capability: read-only is only claimed
// once ReadOnlyMode names the ACP session mode that makes a seat read-only.
type LiveConfig struct {
	// BinaryPath is the devin executable ("" means "devin" from PATH).
	BinaryPath string
	// Args are the arguments that start an ACP server on stdio. Empty means
	// DefaultArgs: ["acp", "--process-model", "in-process"], so the agent runs
	// inside the process this driver starts and can never be delegated to a
	// shared background daemon outside the seat's PID / process-tree kill boundary.
	Args []string
	// BaseEnv is added to the inherited environment of every seat; a seat's
	// spec.Env is layered on top. Values are never logged.
	BaseEnv map[string]string
	// DefaultModel is used when a seat names no model; it is handed to the agent
	// as DEVIN_MODEL, the environment variable `devin acp` reads for it.
	DefaultModel string
	// DefaultThinking is used when a seat names no thinking level. It is sent as
	// the ACP session config option "thinking" (session/set_config_option); an
	// agent that rejects it fails the launch rather than ignoring the request.
	DefaultThinking string
	// DefaultTimeout bounds a session whose spec.Timeout is 0 (0: no deadline).
	DefaultTimeout time.Duration
	// DefaultIdleTimeout bounds silence on a session whose spec.IdleTimeout is 0 (0: none).
	DefaultIdleTimeout time.Duration
	// ReadOnlyMode is the ACP session mode id that makes the agent read-only
	// ("" means the driver cannot enforce read-only and does not claim it).
	ReadOnlyMode string
	// WriteMode, when set, is the session mode id applied to seats that are not
	// read-only.
	WriteMode string
	// AutoApprove makes the driver grant (allow_once) the agent's permission
	// requests for seats that are not read-only. Off by default: every
	// permission request is then denied, since a headless seat has no human.
	// A read-only seat's permission requests are always denied.
	AutoApprove bool
	// SetupTimeout bounds the handshake (initialize .. session setup); 0 means 30s.
	SetupTimeout time.Duration
	// OutputLimit bounds captured transcript and diagnostic bytes (0: proc default).
	OutputLimit int
	// Grace and KillWait tune teardown (0: proc defaults).
	Grace, KillWait time.Duration
}

// Live is the opt-in driver that runs `devin acp` and speaks ACP to it, one
// process and one ACP session per seat.
//
// Capabilities are exactly what the protocol exchange enforces, and no more:
//
//   - enforce_read_only (only when LiveConfig.ReadOnlyMode is set): the
//     session is switched to that mode with session/set_mode and the launch
//     FAILS if the agent does not offer the mode or refuses it; in addition
//     every session/request_permission is answered with a rejection, and the
//     client advertises no fs or terminal capability, so the agent cannot ask
//     this client to write anything. The mode is also watched for the whole
//     session: a session/update that moves a read-only seat to any other mode
//     (current_mode_update) fails the seat closed at once: the turn is
//     cancelled, the process tree killed and Wait returns ErrReadOnlyViolation.
//
// It does NOT claim enforce_write_scope or enforce_tool_allowlist (ACP has no
// such control) nor session_resume (not wired). A seat that needs one is
// rejected by the ceiling or by Launch.
type Live struct {
	cfg  LiveConfig
	caps harness.CapabilitySet
}

var _ harness.Driver = (*Live)(nil)

// NewLive returns the live driver. devin.New() stays the isolated stub.
func NewLive(cfg LiveConfig) *Live {
	caps := harness.NewCapabilitySet()
	if cfg.ReadOnlyMode != "" {
		caps[harness.CapEnforceReadOnly] = struct{}{}
	}
	return &Live{cfg: cfg, caps: caps}
}

// ID implements harness.Driver.
func (l *Live) ID() string { return ID }

// DefaultModel implements harness.DefaultModeler: the model a seat that names
// none runs on ("" when none is configured: the harness's own default, unknown).
func (l *Live) DefaultModel() string { return l.cfg.DefaultModel }

// Capabilities implements harness.Driver.
func (l *Live) Capabilities() harness.CapabilitySet { return l.caps }

// Launch implements harness.Driver. It re-checks the ceiling itself, starts the
// ACP server, and returns once the ACP session is created and configured (a
// read-only seat is never prompted unless its mode is confirmed) with the
// prompt in flight. ctx governs the process: when it ends the whole process
// tree is killed.
func (l *Live) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	if err := harness.EnforceCeiling(ID, spec.Authority, l.caps); err != nil {
		return harness.Seat{}, err
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return harness.Seat{}, errors.New("devin live: prompt is required")
	}
	if spec.SessionID != "" {
		return harness.Seat{}, errors.New("devin live: session resume is not supported")
	}
	dir, err := proc.ResolveWorkdir(spec.Workdir)
	if err != nil {
		return harness.Seat{}, fmt.Errorf("devin live: %w", err)
	}
	model := spec.Model
	if model == "" {
		model = l.cfg.DefaultModel
	}
	thinking := spec.Thinking
	if thinking == "" {
		thinking = l.cfg.DefaultThinking
	}
	for what, v := range map[string]string{"model": model, "thinking": thinking} {
		if v != "" && strings.ContainsAny(v, "\x00\r\n") {
			return harness.Seat{}, fmt.Errorf("devin live: %s must not contain control characters", what)
		}
	}
	s := &Session{cfg: l.cfg, readOnly: spec.Authority.ReadOnly, done: make(chan struct{}), turnDone: make(chan struct{})}
	s.transcript = newBuffer(limitOr(l.cfg.OutputLimit))
	s.diag = newBuffer(limitOr(l.cfg.OutputLimit))

	bin := l.cfg.BinaryPath
	if bin == "" {
		bin = "devin"
	}
	args := l.cfg.Args
	if len(args) == 0 {
		args = append([]string(nil), DefaultArgs...)
	}
	timeout := spec.Timeout
	if timeout == 0 {
		timeout = l.cfg.DefaultTimeout
	}
	idleTimeout := spec.IdleTimeout
	if idleTimeout == 0 {
		idleTimeout = l.cfg.DefaultIdleTimeout
	}
	var modelEnv map[string]string
	if model != "" {
		modelEnv = map[string]string{"DEVIN_MODEL": model}
	}

	// Two OS pipes: the child gets one end of each directly (no copy goroutine
	// that could outlive it), this process keeps the other.
	inR, inW, err := os.Pipe()
	if err != nil {
		return harness.Seat{}, fmt.Errorf("devin live: %w", err)
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		inR.Close()
		inW.Close()
		return harness.Seat{}, fmt.Errorf("devin live: %w", err)
	}
	sess, err := proc.Start(ctx, proc.Config{
		Path: bin, Args: args, Dir: dir,
		Env:         proc.MergeEnv(proc.Environ(), l.cfg.BaseEnv, modelEnv, spec.Env),
		Stdin:       inR, Stdout: outW,
		Timeout:     timeout,
		IdleTimeout: idleTimeout,
		OutputLimit: l.cfg.OutputLimit, Grace: l.cfg.Grace, KillWait: l.cfg.KillWait,
	})
	if err != nil { // Start closed inR and outW
		inW.Close()
		outR.Close()
		return harness.Seat{}, fmt.Errorf("devin live: %w", err)
	}
	s.proc, s.stdin = sess, inW
	c := newConn(touchReader{r: outR, touch: sess.Touch}, inW, s)
	s.conn = c
	go func() {
		// Normally the reader ends by itself (EOF) once the process and its tree
		// are gone, having first delivered everything the agent wrote. A
		// descendant that escaped the group and kept the pipe open must not
		// leak the reader, so it is cut loose after a short drain.
		_ = sess.Wait(context.Background())
		select {
		case <-c.done:
		case <-time.After(time.Second):
		}
		outR.Close()
	}()

	setup := l.cfg.SetupTimeout
	if setup <= 0 {
		setup = 30 * time.Second
	}
	setupCtx, cancel := context.WithTimeout(ctx, setup)
	defer cancel()
	if err := s.setup(setupCtx, dir, thinking, spec.Prompt); err != nil {
		s.abort()
		return harness.Seat{}, fmt.Errorf("devin live: %w", s.explain(err))
	}
	go s.finish()
	return harness.Seat{SeatID: spec.SeatID, Driver: ID, Session: s}, nil
}

func limitOr(n int) int {
	if n <= 0 {
		return proc.DefaultOutputLimit
	}
	return n
}

// Session is one live ACP seat. It implements harness.Session.
type Session struct {
	cfg      LiveConfig
	readOnly bool
	proc     *proc.Session
	conn     *conn
	stdin    *os.File

	sessionID  string
	transcript *buffer
	diag       *buffer // stdout lines that were not JSON-RPC

	mu        sync.Mutex
	stopping  bool
	modeArmed bool   // the read-only mode is confirmed: a later move out of it is a violation
	modeSeen  string // the newest session mode the agent reported ("" none)
	violation error  // a read-only violation, once seen; it outranks every other outcome
	denied    int
	stopStr   string
	err       error
	closedIn  bool
	turnDone  chan struct{} // closed when the prompt turn has a result (or the connection died)
	done      chan struct{} // closed when the session is over
	promptCh  chan promptResult

	usageUpdates  usageFigures
	usageFinal    usageFigures
	usageFinalSet bool
}

type promptResult struct {
	stop string
	err  error
}

var _ harness.Session = (*Session)(nil)
var _ harness.UsageReporter = (*Session)(nil)

// SessionID is the agent's native ACP session id ("" until created).
func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessionID
}

// StopReason is the ACP stop reason of the prompt turn ("" until it ended).
func (s *Session) StopReason() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopStr
}

// Denied is how many permission requests the driver rejected.
func (s *Session) Denied() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.denied
}

// Diagnostics is the agent's stderr and any stdout line that was not JSON-RPC.
func (s *Session) Diagnostics() string { return s.proc.Output() + s.diag.String() }

// PID implements harness.Session.
func (s *Session) PID() int { return s.proc.PID() }

// Output implements harness.Session: the agent's message text and a line per
// tool call, in order, bounded to the newest bytes. The raw JSON-RPC traffic
// is not included.
func (s *Session) Output() string { return s.transcript.String() }

// Wait implements harness.Session.
func (s *Session) Wait(ctx context.Context) error {
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop implements harness.Session: ACP session/cancel first, a short wait for
// the turn to end, then stdin is closed and the whole process tree is killed.
func (s *Session) Stop(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	default:
	}
	s.mu.Lock()
	s.stopping = true
	sid := s.sessionID
	s.mu.Unlock()
	if sid != "" {
		_ = s.conn.notify("session/cancel", map[string]any{"sessionId": sid})
		grace := s.cfg.Grace
		if grace <= 0 {
			grace = proc.DefaultGrace
		}
		select {
		case <-s.turnDone:
		case <-time.After(grace):
		case <-ctx.Done():
		}
	}
	s.closeStdin()
	if err := s.proc.Stop(ctx); err != nil {
		return err
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Session) closeStdin() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closedIn {
		s.closedIn = true
		s.stdin.Close()
	}
}

// abort tears a half-started session down (setup failed). The process is
// killed before Launch returns.
func (s *Session) abort() {
	s.closeStdin()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = s.proc.Stop(ctx)
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	close(s.turnDone)
	close(s.done)
}

// explain adds the agent's stderr tail to a setup failure.
func (s *Session) explain(err error) error {
	if errors.Is(err, errAgentGone) || errors.Is(err, context.DeadlineExceeded) {
		if d := strings.TrimSpace(s.proc.Output()); d != "" {
			return fmt.Errorf("%w (agent stderr: %s)", err, tail(d, 512))
		}
	}
	if s.proc.TimedOut() {
		return proc.ErrTimeout
	}
	return err
}

func tail(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return "..." + s[len(s)-n:]
}

// setup performs initialize, session/new, the mode and config calls, and starts
// the prompt. Any failure fails the launch.
func (s *Session) setup(ctx context.Context, dir, thinking, prompt string) error {
	raw, err := s.conn.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		// No fs and no terminal: the agent cannot ask this client to touch anything.
		"clientCapabilities": map[string]any{"fs": map[string]any{"readTextFile": false, "writeTextFile": false}, "terminal": false},
		"clientInfo":         map[string]any{"name": "wolong", "title": "Wolong"},
	})
	if err != nil {
		return err
	}
	var init struct {
		ProtocolVersion int `json:"protocolVersion"`
	}
	if err := json.Unmarshal(raw, &init); err != nil {
		return fmt.Errorf("initialize: malformed result: %w", err)
	}
	if init.ProtocolVersion != protocolVersion {
		return fmt.Errorf("initialize: agent speaks ACP v%d, this client speaks v%d", init.ProtocolVersion, protocolVersion)
	}

	raw, err = s.conn.call(ctx, "session/new", map[string]any{"cwd": dir, "mcpServers": []any{}})
	if err != nil {
		return err
	}
	var created struct {
		SessionID string `json:"sessionId"`
		Modes     *struct {
			CurrentModeID  string `json:"currentModeId"`
			AvailableModes []struct {
				ID string `json:"id"`
			} `json:"availableModes"`
		} `json:"modes"`
	}
	if err := json.Unmarshal(raw, &created); err != nil || created.SessionID == "" {
		return errors.New("session/new: result has no sessionId")
	}
	s.mu.Lock()
	s.sessionID = created.SessionID
	s.mu.Unlock()

	want := s.cfg.WriteMode
	if s.readOnly {
		want = s.cfg.ReadOnlyMode
	}
	if want != "" {
		if created.Modes == nil {
			return fmt.Errorf("session/new: agent advertises no session modes, cannot set mode %q", want)
		}
		offered := false
		for _, m := range created.Modes.AvailableModes {
			offered = offered || m.ID == want
		}
		if !offered {
			return fmt.Errorf("session/new: agent does not offer session mode %q", want)
		}
		if created.Modes.CurrentModeID != want {
			s.mu.Lock()
			s.modeSeen = "" // anything reported so far is the mode this call replaces
			s.mu.Unlock()
			if _, err := s.conn.call(ctx, "session/set_mode", map[string]any{"sessionId": created.SessionID, "modeId": want}); err != nil {
				return err
			}
		}
	}
	if s.readOnly {
		if err := s.armReadOnlyGuard(); err != nil {
			return err
		}
	}
	if thinking != "" {
		if _, err := s.conn.call(ctx, "session/set_config_option", map[string]any{"sessionId": created.SessionID, "configId": "thinking", "value": thinking}); err != nil {
			return err
		}
	}

	// The prompt turn runs for as long as the session; it is bounded by the
	// process timeout, not by the setup deadline.
	call, err := s.conn.start("session/prompt", map[string]any{
		"sessionId": created.SessionID,
		"prompt":    []any{map[string]any{"type": "text", "text": prompt}},
	})
	if err != nil {
		return err
	}
	// Written before Launch returns, so a Stop right after Launch cancels a
	// turn the agent has already been given.
	s.promptCh = make(chan promptResult, 1)
	go func() {
		raw, err := call.wait(context.Background())
		if err != nil {
			s.promptCh <- promptResult{err: err}
			return
		}
		s.observeFinalUsage(raw)
		var r struct {
			StopReason string `json:"stopReason"`
		}
		if err := json.Unmarshal(raw, &r); err != nil || r.StopReason == "" {
			s.promptCh <- promptResult{err: errors.New("session/prompt: result has no stopReason")}
			return
		}
		s.promptCh <- promptResult{stop: r.StopReason}
	}()
	return nil
}

// armReadOnlyGuard starts enforcing the read-only mode for the rest of the
// session. An agent that already announced another mode after the mode was set
// (an update that raced the set_mode reply) has left read-only: the launch fails.
func (s *Session) armReadOnlyGuard() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.modeArmed = true
	if s.modeSeen != "" && s.modeSeen != s.cfg.ReadOnlyMode {
		return fmt.Errorf("%w: the agent moved to session mode %q during setup", ErrReadOnlyViolation, s.modeSeen)
	}
	return nil
}

// modeChanged handles the agent's report of its current session mode.
func (s *Session) modeChanged(mode string) {
	s.mu.Lock()
	s.modeSeen = mode
	enforce := s.readOnly && s.modeArmed && mode != s.cfg.ReadOnlyMode
	s.mu.Unlock()
	if enforce {
		s.violate(fmt.Errorf("%w: the agent switched to session mode %q", ErrReadOnlyViolation, mode))
	}
}

// violate fails a read-only seat closed: the turn is cancelled and the whole
// process tree killed without waiting for the agent to cooperate. It never
// blocks the connection's reader.
func (s *Session) violate(err error) {
	s.mu.Lock()
	if s.violation != nil {
		s.mu.Unlock()
		return
	}
	s.violation = err
	sid := s.sessionID
	s.mu.Unlock()
	s.transcript.WriteString("[read-only violation: " + oneLine(err.Error()) + "]\n")
	go func() {
		if sid != "" {
			_ = s.conn.notify("session/cancel", map[string]any{"sessionId": sid})
		}
		s.closeStdin()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = s.proc.Stop(ctx)
	}()
}

// finish waits for the prompt turn, then shuts the agent down and settles the
// session's outcome.
func (s *Session) finish() {
	res := <-s.promptCh
	close(s.turnDone)
	s.mu.Lock()
	s.stopStr = res.stop
	s.mu.Unlock()

	// The turn is over: closing stdin is the polite end of an ACP stdio agent;
	// whatever does not exit by itself is killed with its whole tree.
	s.closeStdin()
	grace := s.cfg.Grace
	if grace <= 0 {
		grace = proc.DefaultGrace
	}
	waitCtx, cancel := context.WithTimeout(context.Background(), grace)
	exitErr := s.proc.Wait(waitCtx)
	cancel()
	if errors.Is(exitErr, context.DeadlineExceeded) {
		stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		_ = s.proc.Stop(stopCtx)
		cancel()
		exitErr = nil // killed by us after the turn ended
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.violation != nil:
		s.err = s.violation
	case s.proc.TimedOut():
		s.err = proc.ErrTimeout
	case s.stopping:
		s.err = nil
	case res.err != nil:
		s.err = res.err
		if d := strings.TrimSpace(s.proc.Output()); d != "" && errors.Is(res.err, errAgentGone) {
			s.err = fmt.Errorf("%w (agent stderr: %s)", res.err, tail(d, 512))
		}
	case res.stop != "end_turn":
		s.err = fmt.Errorf("prompt ended with stop reason %q", res.stop)
	default:
		s.err = exitErr
	}
	close(s.done)
}

// request implements handler: the agent's requests to this client.
func (s *Session) request(method string, params json.RawMessage) (any, error) {
	switch method {
	case "session/request_permission":
		var p struct {
			ToolCall struct {
				Title string `json:"title"`
			} `json:"toolCall"`
			Options []struct {
				OptionID string `json:"optionId"`
				Kind     string `json:"kind"`
			} `json:"options"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, &rpcError{Code: codeInvalidParams, Message: "malformed permission request"}
		}
		approve := s.cfg.AutoApprove && !s.readOnly
		prefer := []string{"reject_once", "reject_always"}
		if approve {
			prefer = []string{"allow_once"}
		}
		for _, kind := range prefer {
			for _, o := range p.Options {
				if o.Kind == kind {
					if !approve {
						s.noteDenied(p.ToolCall.Title)
					}
					return map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": o.OptionID}}, nil
				}
			}
		}
		s.noteDenied(p.ToolCall.Title)
		return map[string]any{"outcome": map[string]any{"outcome": "cancelled"}}, nil
	default:
		// fs/* and terminal/* are not advertised, so they are refused.
		return nil, &rpcError{Code: codeMethodNotFound, Message: "method not supported by this client: " + method}
	}
}

func (s *Session) noteDenied(title string) {
	s.mu.Lock()
	s.denied++
	s.mu.Unlock()
	s.transcript.WriteString("[permission denied: " + oneLine(title) + "]\n")
}

// notify implements handler: session/update notifications.
func (s *Session) notify(method string, params json.RawMessage) {
	if method != "session/update" {
		return
	}
	var u struct {
		SessionID string `json:"sessionId"`
		Update    struct {
			Kind          string `json:"sessionUpdate"`
			Title         string `json:"title"`
			CurrentModeID string `json:"currentModeId"`
			ModeID        string `json:"modeId"`
			Content       struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
	}
	if err := json.Unmarshal(params, &u); err != nil {
		return
	}
	if sid := s.SessionID(); sid != "" && u.SessionID != sid {
		return
	}
	s.observeUsageUpdate(params)
	switch u.Update.Kind {
	case "current_mode_update", "mode_update":
		mode := u.Update.CurrentModeID
		if mode == "" {
			mode = u.Update.ModeID
		}
		// An update with no mode id cannot be read as "still read-only": fail closed.
		s.modeChanged(mode)
	case "agent_message_chunk":
		if u.Update.Content.Type == "text" {
			s.transcript.WriteString(u.Update.Content.Text)
		}
	case "tool_call":
		if u.Update.Title != "" {
			s.transcript.WriteString("\n[tool: " + oneLine(u.Update.Title) + "]\n")
		}
	}
}

// junk implements handler: a non-JSON-RPC stdout line is kept as a diagnostic
// and never treated as protocol.
func (s *Session) junk(line []byte) { s.diag.WriteString(string(line) + "\n") }

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

type touchReader struct {
	r     io.Reader
	touch func()
}

func (t touchReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 && t.touch != nil {
		t.touch()
	}
	return n, err
}

// buffer is a bounded newest-bytes text buffer, safe for concurrent use.
type buffer struct {
	mu    sync.Mutex
	b     bytes.Buffer
	limit int
	drop  bool
}

func newBuffer(limit int) *buffer { return &buffer{limit: limit} }

func (b *buffer) WriteString(s string) {
	if s == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.b.WriteString(s)
	if over := b.b.Len() - b.limit; over > 0 {
		keep := append([]byte(nil), b.b.Bytes()[over:]...)
		b.b.Reset()
		b.b.Write(keep)
		b.drop = true
	}
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.drop {
		return "[earlier output truncated]\n" + b.b.String()
	}
	return b.b.String()
}
