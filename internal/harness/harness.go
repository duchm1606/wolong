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

// SeatSpec describes a seat to launch.
type SeatSpec struct {
	SeatID    string
	TaskID    string
	Role      string
	Authority Authority
}

// Seat is a launched seat handle.
type Seat struct {
	SeatID string
	Driver string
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
