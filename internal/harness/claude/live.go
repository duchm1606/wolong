package claude

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
)

// LiveConfig configures the opt-in live claude-code driver. The zero value is
// usable: it runs `claude` from PATH.
type LiveConfig struct {
	// BinaryPath is the claude executable ("" means "claude" from PATH).
	BinaryPath string
	// ExtraArgs are appended to every invocation. They may not carry any flag
	// that sets authority, the model or the session (see deniedExtraFlags):
	// those come only from the seat's SeatSpec, so that every capability the
	// driver declares is enforced by argv it wrote itself.
	ExtraArgs []string
	// BaseEnv is added to the inherited environment of every seat; a seat's
	// spec.Env is layered on top. Values are never logged.
	BaseEnv map[string]string
	// DefaultModel is used when a seat names no model.
	DefaultModel string
	// DefaultTimeout bounds a session whose spec.Timeout is 0 (0: no deadline).
	DefaultTimeout time.Duration
	// DefaultIdleTimeout bounds silence on a session whose spec.IdleTimeout is 0 (0: none).
	DefaultIdleTimeout time.Duration
	// DefaultPermissionMode is the --permission-mode of a seat whose authority
	// constrains nothing ("" means acceptEdits: edits inside the workdir, and
	// anything that would need a human answer is denied).
	DefaultPermissionMode string
	// OutputLimit bounds captured output bytes (0: proc default).
	OutputLimit int
	// Grace and KillWait tune teardown (0: proc defaults).
	Grace, KillWait time.Duration
}

// Live is the opt-in driver that runs the real claude CLI in headless
// (-p) mode, one process per seat.
//
// Capabilities are exactly what the argv enforces, and no more:
//
//   - enforce_read_only: --permission-mode plan, the built-in tool set cut to
//     read tools (--tools) and every write-capable tool denied
//     (--disallowedTools, which wins over any allow rule); MCP servers are
//     not loaded (--strict-mcp-config).
//   - enforce_tool_allowlist: --tools limits the built-in tools to the
//     allowlist, --allowedTools pre-approves exactly it, and --permission-mode
//     dontAsk denies everything not pre-approved.
//   - session_resume: --resume <native session id>.
//
// It does NOT claim enforce_write_scope: claude's path rules cannot confine
// Bash, and a path-scoped write rule is not mechanically verifiable from argv.
// A seat that needs a write scope is rejected by the ceiling.
//
// --permission-prompts none is always passed: in a headless seat nobody can
// answer a prompt, so anything that would prompt is denied instead of hanging.
type Live struct {
	cfg  LiveConfig
	caps harness.CapabilitySet
}

var _ harness.Driver = (*Live)(nil)

// NewLive returns the live driver. claude.New() is unchanged and stays the
// isolated stub; nothing runs a claude process unless a caller registers this.
func NewLive(cfg LiveConfig) *Live {
	return &Live{cfg: cfg, caps: harness.NewCapabilitySet(
		harness.CapEnforceReadOnly,
		harness.CapEnforceToolAllowlist,
		harness.CapSessionResume,
	)}
}

// ID implements harness.Driver.
func (l *Live) ID() string { return ID }

// DefaultModel implements harness.DefaultModeler: the model a seat that names
// none runs on ("" when none is configured: the harness's own default, unknown).
func (l *Live) DefaultModel() string { return l.cfg.DefaultModel }

// Capabilities implements harness.Driver.
func (l *Live) Capabilities() harness.CapabilitySet { return l.caps }

// deniedExtraFlags are the flags ExtraArgs may not carry.
var deniedExtraFlags = []string{
	"--dangerously-skip-permissions", "--allow-dangerously-skip-permissions",
	"--permission-mode", "--permission-prompts", "--permission-prompt-tool",
	"--allowedTools", "--allowed-tools", "--disallowedTools", "--disallowed-tools", "--tools",
	"--model", "--resume", "-r", "--continue", "-c", "--session-id", "--fork-session",
	"--print", "-p", "--add-dir", "--settings", "--setting-sources", "--mcp-config", "--output-format",
}

// writeTools are the built-in tools that can change files or run arbitrary commands.
var writeTools = []string{"Write", "Edit", "MultiEdit", "NotebookEdit", "Bash"}

// readOnlyTools is the built-in tool set of a read-only seat.
var readOnlyTools = []string{"Read", "Grep", "Glob"}

// toolBase is a tool rule's tool name: "Bash(git *)" -> "Bash".
func toolBase(rule string) string {
	name, _, _ := strings.Cut(strings.TrimSpace(rule), "(")
	return name
}

func isIn(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// args derives the claude argv from a spec. The prompt is not in it: it goes
// over stdin, because --allowedTools and --tools are variadic and would
// swallow a trailing positional prompt.
func (l *Live) args(spec harness.SeatSpec) ([]string, error) {
	if f := proc.DeniedFlag(l.cfg.ExtraArgs, deniedExtraFlags...); f != "" {
		return nil, fmt.Errorf("claude live: ExtraArgs may not set %s; it comes from the seat's authority", f)
	}
	// --setting-sources user: the seat runs inside an untrusted repository, so its
	// .claude/settings*.json (hooks, env, permission rules, MCP) must never load;
	// only the operator's own user settings do.
	a := []string{"-p", "--output-format", "stream-json", "--verbose", "--permission-prompts", "none", "--setting-sources", "user"}
	model := spec.Model
	if model == "" {
		model = l.cfg.DefaultModel
	}
	if model != "" {
		if err := proc.ValidFlagValue("model", model); err != nil {
			return nil, err
		}
		a = append(a, "--model", model)
	}
	if spec.Thinking != "" {
		if err := proc.ValidFlagValue("thinking", spec.Thinking); err != nil {
			return nil, err
		}
		a = append(a, "--effort", spec.Thinking)
	}
	if spec.SessionID != "" {
		if err := proc.ValidFlagValue("session id", spec.SessionID); err != nil {
			return nil, err
		}
		a = append(a, "--resume", spec.SessionID)
	}

	auth := spec.Authority
	allow := auth.ToolAllowlist
	switch {
	case auth.ReadOnly:
		// Read-only wins over any allowlist: the allowlist can only narrow it.
		tools := readOnlyTools
		var allowed []string
		if len(allow) > 0 {
			tools, allowed = nil, nil
			for _, r := range allow {
				if isIn(writeTools, toolBase(r)) {
					continue
				}
				allowed = append(allowed, r)
				if b := toolBase(r); !strings.HasPrefix(b, "mcp__") && !isIn(tools, b) {
					tools = append(tools, b)
				}
			}
		}
		a = append(a, "--permission-mode", "plan", "--tools", strings.Join(tools, ","),
			"--disallowedTools", strings.Join(writeTools, ","), "--strict-mcp-config")
		if len(allowed) > 0 {
			a = append(a, "--allowedTools", strings.Join(allowed, ","))
		}
	case len(allow) > 0:
		var tools []string
		for _, r := range allow {
			if b := toolBase(r); b != "" && !strings.HasPrefix(b, "mcp__") && !isIn(tools, b) {
				tools = append(tools, b)
			}
		}
		sort.Strings(tools)
		a = append(a, "--permission-mode", "dontAsk", "--tools", strings.Join(tools, ","),
			"--allowedTools", strings.Join(allow, ","), "--strict-mcp-config")
	default:
		mode := l.cfg.DefaultPermissionMode
		if mode == "" {
			mode = "acceptEdits"
		}
		if err := proc.ValidFlagValue("permission mode", mode); err != nil {
			return nil, err
		}
		a = append(a, "--permission-mode", mode)
	}
	return append(a, l.cfg.ExtraArgs...), nil
}

// liveSession is a claude process whose raw stream-json is translated back to
// the plain assistant text Session.Output has always carried, with the run's
// reported usage retained beside it.
type liveSession struct {
	*proc.Session
}

var _ harness.Session = (*liveSession)(nil)
var _ harness.UsageReporter = (*liveSession)(nil)

// Output implements harness.Session.
func (s *liveSession) Output() string { return claudeText(s.Session.Output()) }

// Usage implements harness.UsageReporter.
func (s *liveSession) Usage() harness.Usage { return claudeUsage(s.Session.Output()) }

// Launch implements harness.Driver. It re-checks the ceiling itself (the
// Registry also does) so a direct caller cannot skip it. ctx governs the
// process: when it ends the whole process tree is killed.
func (l *Live) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	if err := harness.EnforceCeiling(ID, spec.Authority, l.caps); err != nil {
		return harness.Seat{}, err
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return harness.Seat{}, errors.New("claude live: prompt is required")
	}
	dir, err := proc.ResolveWorkdir(spec.Workdir)
	if err != nil {
		return harness.Seat{}, fmt.Errorf("claude live: %w", err)
	}
	argv, err := l.args(spec)
	if err != nil {
		return harness.Seat{}, err
	}
	bin := l.cfg.BinaryPath
	if bin == "" {
		bin = "claude"
	}
	timeout := spec.Timeout
	if timeout == 0 {
		timeout = l.cfg.DefaultTimeout
	}
	idleTimeout := spec.IdleTimeout
	if idleTimeout == 0 {
		idleTimeout = l.cfg.DefaultIdleTimeout
	}
	sess, err := proc.Start(ctx, proc.Config{
		Path: bin, Args: argv, Dir: dir,
		Env:         proc.MergeEnv(proc.Environ(), l.cfg.BaseEnv, spec.Env),
		Stdin:       strings.NewReader(spec.Prompt),
		Timeout:     timeout,
		IdleTimeout: idleTimeout,
		OutputLimit: l.cfg.OutputLimit, Grace: l.cfg.Grace, KillWait: l.cfg.KillWait,
	})
	if err != nil {
		return harness.Seat{}, fmt.Errorf("claude live: %w", err)
	}
	return harness.Seat{SeatID: spec.SeatID, Driver: ID, Session: &liveSession{Session: sess}}, nil
}
