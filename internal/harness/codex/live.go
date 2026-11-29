package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
)

// LiveConfig configures the opt-in live codex driver. The zero value is
// usable: it runs `codex` from PATH with the user's own codex configuration.
type LiveConfig struct {
	// BinaryPath is the codex executable ("" means "codex" from PATH).
	BinaryPath string
	// Model is the default model (-m) of a seat that names none.
	Model string
	// Provider, when set, selects the model provider (-c model_provider=...),
	// e.g. a provider defined in config.toml or by ConfigOverrides.
	Provider string
	// Profile, when set, selects a codex profile (-p).
	Profile string
	// ConfigOverrides are passed as `-c key=value` (sorted by key). This is how
	// a provider such as DeepSeek is defined without touching config.toml:
	//   model_providers.deepseek.base_url = https://...
	//   model_providers.deepseek.env_key  = DEEPSEEK_API_KEY
	//   model_providers.deepseek.wire_api = "responses"
	// Codex 0.146.1 accepts only wire_api = "responses" for a custom provider
	// ("chat" is rejected), so a Chat-Completions-style provider must be fronted
	// by a Responses-compatible endpoint.
	// Values are TOML (a value that does not parse is taken as a plain string).
	// Keys that set the sandbox are reserved to the driver: see reservedConfig.
	ConfigOverrides map[string]string
	// ExtraArgs are appended to every invocation. They may not carry a flag
	// that sets the sandbox, the working root, the model, the profile or
	// configuration (see deniedExtraFlags).
	ExtraArgs []string
	// BaseEnv is added to the inherited environment of every seat; a seat's
	// spec.Env is layered on top. Values are never logged.
	BaseEnv map[string]string
	// DefaultTimeout bounds a session whose spec.Timeout is 0 (0: no deadline).
	DefaultTimeout time.Duration
	// DefaultIdleTimeout bounds silence on a session whose spec.IdleTimeout is 0 (0: none).
	DefaultIdleTimeout time.Duration
	// UnrestrictedWrite runs a seat whose authority constrains nothing (neither
	// ReadOnly nor a WriteScope) with `-s danger-full-access`: no sandbox, the
	// host user's own permissions. It never loosens a constrained seat: a
	// ReadOnly seat still gets `-s read-only` and a WriteScope seat still gets
	// `-s workspace-write`. Off by default, where such a seat gets the
	// workspace-write sandbox of its workdir.
	UnrestrictedWrite bool
	// OutputLimit bounds captured output bytes (0: proc default).
	OutputLimit int
	// Grace and KillWait tune teardown (0: proc defaults).
	Grace, KillWait time.Duration
}

// Live is the opt-in driver that runs the real `codex exec` CLI, one process
// per seat.
//
// Capabilities are exactly what the argv enforces, and no more:
//
//   - enforce_read_only: -s read-only (the sandbox cannot write).
//   - enforce_write_scope: -s workspace-write with the sandbox's writable roots
//     cut down to exactly the scope (-C <first scope dir>, --add-dir for the
//     others) and the temp-dir roots excluded; every scope path must be an
//     existing directory inside the workdir.
//
// It does NOT claim enforce_tool_allowlist (codex has no per-tool allowlist)
// and does NOT claim session_resume (`codex exec resume` takes no -s/-C, so
// the sandbox could not be pinned by argv the same way). A seat that needs
// either is rejected by the ceiling or by Launch.
type Live struct {
	cfg  LiveConfig
	caps harness.CapabilitySet
}

var _ harness.Driver = (*Live)(nil)

// NewLive returns the live driver. codex.New() is unchanged and stays the
// isolated stub; nothing runs a codex process unless a caller registers this.
func NewLive(cfg LiveConfig) *Live {
	return &Live{cfg: cfg, caps: harness.NewCapabilitySet(
		harness.CapEnforceReadOnly,
		harness.CapEnforceWriteScope,
	)}
}

// ID implements harness.Driver.
func (l *Live) ID() string { return ID }

// DefaultModel implements harness.DefaultModeler: the model a seat that names
// none runs on ("" when none is configured: the harness's own default, unknown).
func (l *Live) DefaultModel() string { return l.cfg.Model }

// Capabilities implements harness.Driver.
func (l *Live) Capabilities() harness.CapabilitySet { return l.caps }

var deniedExtraFlags = []string{
	"--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--yolo",
	"-s", "--sandbox", "-C", "--cd", "--add-dir",
	"-m", "--model", "-p", "--profile", "-c", "--config", "--oss", "--local-provider",
	"--ignore-user-config",
	"-o", "--output-last-message", // the driver reads the agent's answer from its own file
}

// reservedConfig are the -c keys only the driver may set, because they decide
// what the sandbox allows.
var reservedConfig = []string{"sandbox_mode", "sandbox_workspace_write", "approval_policy", "default_permissions", "permissions"}

func reserved(key string) bool {
	root, _, _ := strings.Cut(key, ".")
	for _, r := range reservedConfig {
		if root == r {
			return true
		}
	}
	return false
}

func validConfigKey(k string) bool {
	return k != "" && !strings.HasPrefix(k, "-") && !strings.ContainsAny(k, "=\x00\r\n \t")
}

// args derives the `codex exec` argv from a spec, the resolved workdir and the
// file codex writes its last message to (-o). The prompt is not in it: it goes
// over stdin (the trailing "-").
func (l *Live) args(spec harness.SeatSpec, workdir, lastMessageFile string) ([]string, error) {
	if f := proc.DeniedFlag(l.cfg.ExtraArgs, deniedExtraFlags...); f != "" {
		return nil, fmt.Errorf("codex live: ExtraArgs may not set %s; it comes from the seat's authority or LiveConfig", f)
	}
	if spec.SessionID != "" {
		return nil, errors.New("codex live: session resume is not supported (the sandbox cannot be pinned on `codex exec resume`)")
	}
	a := []string{"exec", "--color", "never", "--json"}

	root := workdir
	var more []string
	var sandbox string
	writable := []string{workdir} // what a workspace-write launch pins writable_roots to
	switch auth := spec.Authority; {
	case auth.ReadOnly:
		sandbox = "read-only"
	case len(auth.WriteScope) > 0:
		sandbox = "workspace-write"
		var scope []string
		for _, p := range auth.WriteScope {
			dir, err := proc.ResolveInside(workdir, p)
			if err != nil {
				return nil, fmt.Errorf("codex live: write scope: %w", err)
			}
			if !isIn(scope, dir) {
				scope = append(scope, dir)
			}
		}
		root, more = scope[0], scope[1:]
		writable = scope
	case l.cfg.UnrestrictedWrite:
		sandbox = "danger-full-access"
	default:
		sandbox = "workspace-write"
	}
	a = append(a, "-s", sandbox, "-C", root)
	for _, d := range more {
		a = append(a, "--add-dir", d)
	}
	if sandbox == "workspace-write" {
		// Pin the writable roots by argv: a -c override beats the operator's own
		// config.toml, which could otherwise add roots (a home directory, /etc)
		// that this seat's authority never granted.
		wr, err := tomlStringArray(writable)
		if err != nil {
			return nil, err
		}
		a = append(a, "-c", "sandbox_workspace_write.writable_roots="+wr)
		if len(spec.Authority.WriteScope) > 0 {
			// The temp dirs are writable roots by default; a write scope excludes them.
			a = append(a, "-c", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "-c", "sandbox_workspace_write.exclude_slash_tmp=true")
		}
	}

	model := spec.Model
	if model == "" {
		model = l.cfg.Model
	}
	if model != "" {
		if err := proc.ValidFlagValue("model", model); err != nil {
			return nil, err
		}
		a = append(a, "-m", model)
	}
	if l.cfg.Profile != "" {
		if err := proc.ValidFlagValue("profile", l.cfg.Profile); err != nil {
			return nil, err
		}
		a = append(a, "-p", l.cfg.Profile)
	}
	if l.cfg.Provider != "" {
		if err := proc.ValidFlagValue("provider", l.cfg.Provider); err != nil {
			return nil, err
		}
		a = append(a, "-c", "model_provider="+l.cfg.Provider)
	}
	if spec.Thinking != "" {
		if err := proc.ValidFlagValue("thinking", spec.Thinking); err != nil {
			return nil, err
		}
		a = append(a, "-c", "model_reasoning_effort="+spec.Thinking)
	}
	keys := make([]string, 0, len(l.cfg.ConfigOverrides))
	for k := range l.cfg.ConfigOverrides {
		if !validConfigKey(k) {
			return nil, fmt.Errorf("codex live: invalid config override key %q", k)
		}
		if reserved(k) {
			return nil, fmt.Errorf("codex live: config override %q is reserved: the sandbox comes from the seat's authority", k)
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := l.cfg.ConfigOverrides[k]
		if strings.ContainsAny(v, "\x00") {
			return nil, fmt.Errorf("codex live: config override %q has an invalid value", k)
		}
		a = append(a, "-c", k+"="+v)
	}
	a = append(a, l.cfg.ExtraArgs...)
	return append(a, "-o", lastMessageFile, "-"), nil
}

// lastMessageSession is a codex process whose Output is the agent's last
// message, not the interleaved terminal transcript.
//
// `codex exec` prints its whole session to the terminal, and that transcript
// begins with an echo of the prompt it was sent ("user", the prompt, "codex"),
// so a caller that parses the captured output for an answer would read the
// prompt's own text as the agent's. `-o <file>` makes codex write only the
// agent's final message to a file. The file lives in a directory of its own,
// outside the worktree (it can never dirty git status), that is removed as soon
// as the process has ended and the message has been read.
type lastMessageSession struct {
	*proc.Session
	dir, file   string
	outputLimit int

	once sync.Once
	last string // the last message, read once the process ended
}

var _ harness.Session = (*lastMessageSession)(nil)
var _ harness.UsageReporter = (*lastMessageSession)(nil)

func readFileTail(path string, limit int) ([]byte, error) {
	if limit <= 0 {
		limit = proc.DefaultOutputLimit
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > int64(limit) {
		if _, err := f.Seek(-int64(limit), io.SeekEnd); err != nil {
			return nil, err
		}
	}
	return io.ReadAll(io.LimitReader(f, int64(limit)))
}

// collect reads the last message and removes its directory. It is called once
// the process has ended, and is idempotent.
func (s *lastMessageSession) collect() {
	s.once.Do(func() {
		if b, err := readFileTail(s.file, s.outputLimit); err == nil {
			s.last = strings.TrimSpace(string(b))
		}
		_ = os.RemoveAll(s.dir)
	})
}

// Wait implements harness.Session.
func (s *lastMessageSession) Wait(ctx context.Context) error {
	err := s.Session.Wait(ctx)
	if s.Session.PID() == 0 { // ended (a ctx that ended first leaves the session running)
		s.collect()
	}
	return err
}

// Stop implements harness.Session.
func (s *lastMessageSession) Stop(ctx context.Context) error {
	err := s.Session.Stop(ctx)
	if s.Session.PID() == 0 {
		s.collect()
	}
	return err
}

// Output implements harness.Session: the agent's last message once the process
// has ended and wrote one. While it runs, or when codex wrote none (it failed
// before answering), it is curated text only: the newest agent message of the
// event stream, else whatever plain text codex printed (an error before it could
// answer). It never returns an event frame of the JSON stream: a frame carries
// tool calls, commands and their output verbatim (credentials included), which
// is a raw transcript, not an answer. With nothing curated yet it is "".
func (s *lastMessageSession) Output() string {
	if s.Session.PID() == 0 {
		s.collect()
		if s.last != "" {
			return s.last
		}
	}
	raw := s.Session.Output()
	if text, ok := codexAgentText(raw); ok {
		return text
	}
	return withoutEventFrames(raw)
}

// withoutEventFrames drops every line of raw that is a JSON object (an event
// frame, whatever its type, or a frame cut short by the bounded capture) and
// keeps the plain text lines.
func withoutEventFrames(raw string) string {
	lines := strings.Split(raw, "\n")
	kept := lines[:0]
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "{") || strings.HasPrefix(t, "[earlier output truncated]") {
			continue
		}
		kept = append(kept, l)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

// Usage implements harness.UsageReporter.
func (s *lastMessageSession) Usage() harness.Usage { return codexUsage(s.Session.Output()) }

// tomlStringArray renders paths as a TOML array of basic strings, the form
// codex parses a -c value as. JSON string escapes are a subset of TOML's.
func tomlStringArray(items []string) (string, error) {
	var b strings.Builder
	b.WriteByte('[')
	for i, s := range items {
		if strings.ContainsAny(s, "\x00\r\n") {
			return "", fmt.Errorf("codex live: path %q has control characters", s)
		}
		if i > 0 {
			b.WriteByte(',')
		}
		q, err := json.Marshal(s)
		if err != nil {
			return "", err
		}
		b.Write(q)
	}
	b.WriteByte(']')
	return b.String(), nil
}

func isIn(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Launch implements harness.Driver. It re-checks the ceiling itself (the
// Registry also does) so a direct caller cannot skip it. ctx governs the
// process: when it ends the whole process tree is killed.
func (l *Live) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	if err := harness.EnforceCeiling(ID, spec.Authority, l.caps); err != nil {
		return harness.Seat{}, err
	}
	if strings.TrimSpace(spec.Prompt) == "" {
		return harness.Seat{}, errors.New("codex live: prompt is required")
	}
	dir, err := proc.ResolveWorkdir(spec.Workdir)
	if err != nil {
		return harness.Seat{}, fmt.Errorf("codex live: %w", err)
	}
	msgDir, err := os.MkdirTemp("", "wolong-codex-")
	if err != nil {
		return harness.Seat{}, fmt.Errorf("codex live: %w", err)
	}
	msgFile := filepath.Join(msgDir, "last-message.txt")
	argv, err := l.args(spec, dir, msgFile)
	if err != nil {
		_ = os.RemoveAll(msgDir)
		return harness.Seat{}, err
	}
	bin := l.cfg.BinaryPath
	if bin == "" {
		bin = "codex"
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
		_ = os.RemoveAll(msgDir)
		return harness.Seat{}, fmt.Errorf("codex live: %w", err)
	}
	ls := &lastMessageSession{Session: sess, dir: msgDir, file: msgFile, outputLimit: l.cfg.OutputLimit}
	go func() { // nobody may ever call Wait/Output: the directory still goes
		_ = sess.Wait(context.Background())
		ls.collect()
	}()
	return harness.Seat{SeatID: spec.SeatID, Driver: ID, Session: ls}, nil
}
