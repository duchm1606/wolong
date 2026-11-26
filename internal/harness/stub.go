package harness

import (
	"context"
	"sync"
)

// Stub is a local, isolated in-memory Driver: it records launches and never
// spawns a process or touches the network. Vendor adapter packages wrap it
// with their own ID and capability set until live adapters exist.
type Stub struct {
	id   string
	caps CapabilitySet
	mu   sync.Mutex
	log  []SeatSpec
}

// NewStub builds a stub driver.
func NewStub(id string, caps CapabilitySet) *Stub { return &Stub{id: id, caps: caps} }

// ID implements Driver.
func (s *Stub) ID() string { return s.id }

// Capabilities implements Driver.
func (s *Stub) Capabilities() CapabilitySet { return s.caps }

// Launch implements Driver by recording the spec only.
func (s *Stub) Launch(_ context.Context, spec SeatSpec) (Seat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if spec.Env != nil { // the recorded copy must not alias the caller's map
		env := make(map[string]string, len(spec.Env))
		for k, v := range spec.Env {
			env[k] = v
		}
		spec.Env = env
	}
	s.log = append(s.log, spec)
	return Seat{SeatID: spec.SeatID, Driver: s.id}, nil
}

// Launched returns a copy of the recorded launches.
func (s *Stub) Launched() []SeatSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SeatSpec(nil), s.log...)
}

var _ Driver = (*Stub)(nil)
