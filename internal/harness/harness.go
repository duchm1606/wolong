// Package harness is the vendor-agnostic seam between Core and coding-agent
// harnesses. Core reads only a driver's capabilities, never its name's
// meaning: a driver ID is an opaque registry key. The Harness Enforcement
// Ceiling lives here so no driver can be launched with more authority than it
// can mechanically enforce.
package harness

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Capability is something a harness can mechanically enforce.
type Capability string

const (
	// CapEnforceReadOnly: the harness can run a seat that provably cannot write.
	CapEnforceReadOnly Capability = "enforce_read_only"
	// CapEnforceWriteScope: the harness can confine writes to a path scope.
	CapEnforceWriteScope Capability = "enforce_write_scope"
	// CapEnforceToolAllowlist: the harness can restrict which tools a seat may use.
	CapEnforceToolAllowlist Capability = "enforce_tool_allowlist"
	// CapSessionResume: the harness can resume a parked session by native ID.
	CapSessionResume Capability = "session_resume"
)

// CapabilitySet is an immutable-by-convention set of capabilities.
type CapabilitySet map[Capability]struct{}

// NewCapabilitySet builds a set.
func NewCapabilitySet(caps ...Capability) CapabilitySet {
	s := make(CapabilitySet, len(caps))
	for _, c := range caps {
		s[c] = struct{}{}
	}
	return s
}

// Has reports membership.
func (s CapabilitySet) Has(c Capability) bool { _, ok := s[c]; return ok }

// List returns the capabilities sorted.
func (s CapabilitySet) List() []Capability {
	out := make([]Capability, 0, len(s))
	for c := range s {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Authority is what a seat is being asked to hold.
type Authority struct {
	// ReadOnly demands a mechanically read-only seat.
	ReadOnly bool
	// WriteScope, when non-empty, demands writes confined to these paths.
	WriteScope []string
	// ToolAllowlist, when non-empty, demands the seat be limited to these tools.
	ToolAllowlist []string
}

// Required returns the capabilities this authority relies on.
func (a Authority) Required() []Capability {
	var out []Capability
	if a.ReadOnly {
		out = append(out, CapEnforceReadOnly)
	}
	if len(a.WriteScope) > 0 {
		out = append(out, CapEnforceWriteScope)
	}
	if len(a.ToolAllowlist) > 0 {
		out = append(out, CapEnforceToolAllowlist)
	}
	return out
}

// CeilingError reports authority requested above what a harness can enforce.
type CeilingError struct {
	Driver  string
	Missing []Capability
}

func (e *CeilingError) Error() string {
	m := make([]string, len(e.Missing))
	for i, c := range e.Missing {
		m[i] = string(c)
	}
	return fmt.Sprintf("harness enforcement ceiling: driver %q cannot enforce %s", e.Driver, strings.Join(m, ", "))
}

// EnforceCeiling rejects authority a capability set cannot enforce.
func EnforceCeiling(driver string, a Authority, caps CapabilitySet) error {
	var missing []Capability
	for _, c := range a.Required() {
		if !caps.Has(c) {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return &CeilingError{Driver: driver, Missing: missing}
	}
	return nil
}

// SeatSpec describes a seat to launch. The first four fields are what Core
// decides; the rest are the optional process parameters a live driver needs
// and a stub ignores. Every optional field's zero value means "driver default".
type SeatSpec struct {
	SeatID    string
	TaskID    string
	Role      string
	Authority Authority

	// Workdir is the directory the seat's process runs in.
	Workdir string
	// Prompt is the initial instruction handed to the harness.
	Prompt string
	// SessionID, when set, resumes that native session instead of starting a
	// fresh one (only meaningful to a driver with CapSessionResume).
	SessionID string
	// Model and Thinking select the model and reasoning level (opaque strings).
	Model    string
	Thinking string
	// Env is extra environment (KEY -> value) added to the driver's base
	// environment. A driver must not log values.
	Env map[string]string
	// Timeout bounds the whole session; 0 means no wall-clock deadline.
	Timeout time.Duration
	// IdleTimeout bounds how long the session may produce no output before its
	// process tree is killed; 0 means driver default (or none).
	IdleTimeout time.Duration
}

// Seat is a launched seat handle.
type Seat struct {
	SeatID string
	Driver string
	// Session is the live process behind the seat. It is nil for a driver that
	// does not run a process (the Stub), so callers must nil-check it.
	Session Session
}

// Session is the process/session seam of a live seat. All methods are safe for
// concurrent use.
type Session interface {
	// PID is the operating-system process ID of the seat's process, or 0 when
	// there is none (yet, or any more).
	PID() int
	// Wait blocks until the session ends and returns nil for a clean exit.
	// If ctx ends first it returns ctx.Err() and leaves the session running.
	Wait(ctx context.Context) error
	// Stop asks the session to end (graceful first, then forcible if ctx ends
	// before it exits) and returns once it has. Stopping an ended session is a no-op.
	Stop(ctx context.Context) error
	// Output is the session's captured output so far (stdout and stderr,
	// interleaved, bounded by the driver).
	Output() string
}

// Usage is what a finished seat consumed, as its harness reported it. It is
// optional on purpose: a harness that cannot say (or a run that ended before it
// could) yields Reported == false, and every other field is then meaningless.
// An absent figure is never a zero: CostUSD is nil when the harness gave tokens
// but no price, and Reported is false when it gave nothing.
type Usage struct {
	// Reported is true when the harness stated usage for the run.
	Reported         bool
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	// CostUSD is nil when the cost is unknown (not the same as free).
	CostUSD *float64
	// Model is the model the harness says it ran, "" when it did not say.
	Model string
}

// UsageReporter is the optional capability of a Session that can say what it
// consumed. Callers assert it (`s.(harness.UsageReporter)`) instead of Session
// growing a method, so a session that cannot report (the Stub, a test double)
// stays a valid Session. Usage is meaningful once the session has ended.
type UsageReporter interface {
	Usage() Usage
}

// Driver is the one interface a harness adapter implements.
type Driver interface {
	// ID is the opaque registry key.
	ID() string
	// Capabilities declares what the harness can mechanically enforce.
	Capabilities() CapabilitySet
	// Launch starts a seat. It is only called after the ceiling check passed.
	Launch(ctx context.Context, spec SeatSpec) (Seat, error)
}

// Registry holds registered drivers.
type Registry struct {
	mu      sync.RWMutex
	drivers map[string]Driver
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry { return &Registry{drivers: map[string]Driver{}} }

// Register adds a driver; duplicate IDs are an error.
func (r *Registry) Register(d Driver) error {
	if d == nil || d.ID() == "" {
		return errors.New("harness: driver needs a non-empty ID")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, dup := r.drivers[d.ID()]; dup {
		return fmt.Errorf("harness: driver %q already registered", d.ID())
	}
	r.drivers[d.ID()] = d
	return nil
}

// IDs lists registered driver IDs sorted.
func (r *Registry) IDs() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.drivers))
	for id := range r.drivers {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Capabilities returns a driver's capabilities.
func (r *Registry) Capabilities(id string) (CapabilitySet, error) {
	d, err := r.get(id)
	if err != nil {
		return nil, err
	}
	return d.Capabilities(), nil
}

func (r *Registry) get(id string) (Driver, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	d, ok := r.drivers[id]
	if !ok {
		return nil, fmt.Errorf("harness: unknown driver %q", id)
	}
	return d, nil
}

// DefaultModeler is implemented by a driver that knows which model a seat that
// names none runs on (an operator-configured default). It is optional: a driver
// that does not implement it, or answers "", leaves the model unknown.
type DefaultModeler interface {
	DefaultModel() string
}

// DefaultModel is the model a seat that names none runs on with driver id, ""
// when the driver does not say (or is not registered).
func (r *Registry) DefaultModel(id string) string {
	d, err := r.get(id)
	if err != nil {
		return ""
	}
	if dm, ok := d.(DefaultModeler); ok {
		return dm.DefaultModel()
	}
	return ""
}

// CheckCeiling verifies authority against a registered driver's capabilities.
func (r *Registry) CheckCeiling(id string, a Authority) error {
	d, err := r.get(id)
	if err != nil {
		return err
	}
	return EnforceCeiling(id, a, d.Capabilities())
}

// Launch enforces the ceiling and only then asks the driver to launch.
func (r *Registry) Launch(ctx context.Context, id string, spec SeatSpec) (Seat, error) {
	d, err := r.get(id)
	if err != nil {
		return Seat{}, err
	}
	if err := EnforceCeiling(id, spec.Authority, d.Capabilities()); err != nil {
		return Seat{}, err
	}
	return d.Launch(ctx, spec)
}
