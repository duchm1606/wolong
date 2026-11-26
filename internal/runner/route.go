package runner

import (
	"errors"
	"fmt"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// Roles the routing table is keyed by.
const (
	RoleScout    = "scout"
	RoleBuilder  = "builder"
	RoleVerifier = "verifier"
	RoleReviewer = "reviewer"
)

// Route is a resolved seat route: which registered driver runs a role, with
// which model and thinking level.
type Route struct {
	DriverID string
	Model    string
	Thinking string
	// Configured is true when the routing table named this route; false when it
	// is a fallback to a registered driver capable of the authority.
	Configured bool
}

// family is what "an independent harness" means: a different driver, or at
// least a different model of the same driver.
func (r Route) sameDriver(o Route) bool { return r.DriverID == o.DriverID }
func (r Route) sameFamily(o Route) bool { return r.DriverID == o.DriverID && r.Model == o.Model }

// ErrNoRoute is returned when no registered driver can run a seat with the
// authority a role needs, however the routing table is written.
var ErrNoRoute = errors.New("runner: no registered harness can enforce the seat's authority")

// resolveRoute picks the route of one role. The configured route comes first,
// then every registered driver (sorted by id); a candidate whose driver cannot
// mechanically enforce auth is never returned, so the Harness Enforcement
// Ceiling is obeyed on every path including the fallback.
//
// When avoid is set (an independent verifier or reviewer of a builder's work)
// a candidate on a different driver is preferred, then one on a different
// model of the same driver; only when neither exists is the builder's own
// family returned (independent is false then, and the caller says so).
func resolveRoute(reg *harness.Registry, routing contract.RoutingConfig, role string, auth harness.Authority, avoid *Route) (route Route, independent bool, err error) {
	var cands []Route
	for _, r := range routing.Routes {
		if r.Role == role {
			cands = append(cands, Route{DriverID: r.DriverID, Model: r.Model, Thinking: r.Thinking, Configured: true})
		}
	}
	for _, id := range reg.IDs() {
		cands = append(cands, Route{DriverID: id})
	}
	var valid []Route
	for _, c := range cands {
		if reg.CheckCeiling(c.DriverID, auth) != nil {
			continue
		}
		valid = append(valid, c)
	}
	if len(valid) == 0 {
		return Route{}, false, fmt.Errorf("%w (role %s)", ErrNoRoute, role)
	}
	if avoid == nil {
		return valid[0], true, nil
	}
	for _, c := range valid {
		if !c.sameDriver(*avoid) {
			return c, true, nil
		}
	}
	for _, c := range valid {
		if !c.sameFamily(*avoid) {
			return c, true, nil
		}
	}
	return valid[0], false, nil
}
