package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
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

// Capabilities implements harness.Driver.
func (l *Live) Capabilities() harness.CapabilitySet { return l.caps }

var deniedExtraFlags = []string{
	"--dangerously-bypass-approvals-and-sandbox", "--full-auto", "--yolo",
	"-s", "--sandbox", "-C", "--cd", "--add-dir",
	"-m", "--model", "-p", "--profile", "-c", "--config", "--oss", "--local-provider",
	"--ignore-user-config",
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

// args derives the `codex exec` argv from a spec and the resolved workdir. The
// prompt is not in it: it goes over stdin (the trailing "-").
func (l *Live) args(spec harness.SeatSpec, workdir string) ([]string, error) {
	if f := proc.DeniedFlag(l.cfg.ExtraArgs, deniedExtraFlags...); f != "" {
		return nil, fmt.Errorf("codex live: ExtraArgs may not set %s; it comes from the seat's authority or LiveConfig", f)
	}
	if spec.SessionID != "" {
		return nil, errors.New("codex live: session resume is not supported (the sandbox cannot be pinned on `codex exec resume`)")
	}
	a := []string{"exec", "--color", "never"}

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
	return append(a, "-"), nil
}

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
	argv, err := l.args(spec, dir)
	if err != nil {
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
	sess, err := proc.Start(ctx, proc.Config{
		Path: bin, Args: argv, Dir: dir,
		Env:     proc.MergeEnv(proc.Environ(), l.cfg.BaseEnv, spec.Env),
		Stdin:   strings.NewReader(spec.Prompt),
		Timeout: timeout, OutputLimit: l.cfg.OutputLimit, Grace: l.cfg.Grace, KillWait: l.cfg.KillWait,
	})
	if err != nil {
		return harness.Seat{}, fmt.Errorf("codex live: %w", err)
	}
	return harness.Seat{SeatID: spec.SeatID, Driver: ID, Session: sess}, nil
}
