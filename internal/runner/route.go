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
	return resolveSeatRoute(reg, routing, role, auth, avoid, 1)
}

// resolveSeatRoute is resolveRoute for the seatIndex-th (1-based) seat of a
// role. A Team of Reviewers is spread across the distinct harness/model routes
// available: seat i takes the (i-1)th route (modulo how many there are) of the
// most independent class, so two reviewers do not share one blind spot when
// another route exists, and a seat that is re-run alone after a restart lands on
// the same route as before. With one route, every seat shares it.
func resolveSeatRoute(reg *harness.Registry, routing contract.RoutingConfig, role string, auth harness.Authority, avoid *Route, seatIndex int) (route Route, independent bool, err error) {
	var cands []Route
	for _, r := range routing.Routes {
		if r.Role == role {
			cands = append(cands, Route{DriverID: r.DriverID, Model: r.Model, Thinking: r.Thinking, Configured: true})
		}
	}
	// Only registered drivers are ever candidates (CheckCeiling refuses an unknown
	// id), so a configured route naming a driver the daemon did not register - for
	// example a no-op stub it deliberately left out of a live runner - is skipped.
	for _, id := range reg.IDs() {
		cands = append(cands, Route{DriverID: id})
	}
	var valid []Route
	seen := map[[2]string]bool{}
	for _, c := range cands {
		if reg.CheckCeiling(c.DriverID, auth) != nil || seen[[2]string{c.DriverID, c.Model}] {
			continue
		}
		seen[[2]string{c.DriverID, c.Model}] = true
		valid = append(valid, c)
	}
	if len(valid) == 0 {
		return Route{}, false, fmt.Errorf("%w (role %s)", ErrNoRoute, role)
	}
	pick := func(list []Route) Route {
		if seatIndex < 1 {
			seatIndex = 1
		}
		return list[(seatIndex-1)%len(list)]
	}
	if avoid == nil {
		return pick(valid), true, nil
	}
	var otherDriver, otherModel []Route
	for _, c := range valid {
		switch {
		case !c.sameDriver(*avoid):
			otherDriver = append(otherDriver, c)
		case !c.sameFamily(*avoid):
			otherModel = append(otherModel, c)
		}
	}
	switch {
	case len(otherDriver) > 0:
		return pick(otherDriver), true, nil
	case len(otherModel) > 0:
		return pick(otherModel), true, nil
	}
	return pick(valid), false, nil
}
