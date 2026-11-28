package runner

import (
	"errors"
	"fmt"
	"sort"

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
	// Effective is the model the seat actually runs on: Model, or the driver's
	// configured default when Model is empty ("" when nobody knows: the harness's
	// own default). It is what verdicts and usage are attributed to.
	Effective string
	// Remote is true when no harness of THIS host can run the route: only another
	// host advertised the driver, so the seat can only be placed there.
	Remote bool
}

func (r Route) sameDriver(o Route) bool { return r.DriverID == o.DriverID }

// independentOf reports whether r is demonstrably a different harness family
// from o: a different driver, or the same driver on a different model where BOTH
// models are known. An unknown model ("") is never claimed to differ from
// anything: independence fails closed.
func (r Route) independentOf(o Route) bool {
	if r.DriverID != o.DriverID {
		return true
	}
	return r.Effective != "" && o.Effective != "" && r.Effective != o.Effective
}

// modelLabel is how a route's model is shown and attributed: the effective
// model, "" when unknown.
func (r Route) modelLabel() string { return r.Effective }

// withEffective fills in the effective model of a route from the registry.
func withEffective(reg *harness.Registry, r Route) Route {
	r.Effective = r.Model
	if r.Effective == "" && reg != nil {
		r.Effective = reg.DefaultModel(r.DriverID)
	}
	return r
}

// ErrNoRoute is returned when no registered driver can run a seat with the
// authority a role needs, however the routing table is written.
var ErrNoRoute = errors.New("runner: no registered harness can enforce the seat's authority")

// resolveRoute picks the route of one role on this host's own harnesses. The
// configured route comes first, then every registered driver (sorted by id); a
// candidate whose driver cannot mechanically enforce auth is never returned, so
// the Harness Enforcement Ceiling is obeyed on every path including the fallback.
// See resolveSeatRoute for how avoid is honoured.
func resolveRoute(reg *harness.Registry, routing contract.RoutingConfig, role string, auth harness.Authority, avoid *Route) (route Route, independent bool, err error) {
	return resolveSeatRoute(reg, routing, role, auth, avoid, 1, nil)
}

// resolveSeatRoute is resolveRoute for the seatIndex-th (1-based) seat of a
// role. fleet, for a read-only seat Core may place on another host, maps the
// drivers online hosts advertised to their capabilities: a driver only another
// host runs is then a candidate too (Remote), checked against the capabilities
// advertised for it (Core re-checks against the host it picks).
//
// Without avoid the configured routes come first. With avoid (an independent
// verifier or reviewer of a builder's work) a route demonstrably independent of
// the builder is preferred: on a different driver, then on a different KNOWN
// model of the same driver (see independentOf), configured routes before
// fallbacks in each class. A fallback that names no model is never "a different
// model": it runs on the driver's default, which may well be the builder's. When
// no independent route exists the configured route is kept as configured (model
// and thinking included) and independent is false, so the caller says so.
//
// A Team of Reviewers is spread across the routes of the chosen class: seat i
// takes the (i-1)th (modulo how many there are), so two reviewers do not share
// one blind spot when another route exists, and a seat that is re-run alone
// after a restart lands on the same route as before.
func resolveSeatRoute(reg *harness.Registry, routing contract.RoutingConfig, role string, auth harness.Authority, avoid *Route, seatIndex int, fleet map[string][]string) (route Route, independent bool, err error) {
	var cands []Route
	for _, r := range routing.Routes {
		if r.Role == role {
			cands = append(cands, Route{DriverID: r.DriverID, Model: r.Model, Thinking: r.Thinking, Configured: true})
		}
	}
	// Only registered (or, for a read-only seat, advertised) drivers are ever
	// candidates, so a configured route naming a driver nobody runs - for example a
	// no-op stub a live runner deliberately left out - is skipped.
	for _, id := range reg.IDs() {
		cands = append(cands, Route{DriverID: id})
	}
	if auth.ReadOnly {
		ids := make([]string, 0, len(fleet))
		for id := range fleet {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			cands = append(cands, Route{DriverID: id})
		}
	}
	capable := func(c *Route) bool {
		if reg.CheckCeiling(c.DriverID, auth) == nil {
			return true
		}
		caps, ok := fleet[c.DriverID]
		if !auth.ReadOnly || !ok {
			return false
		}
		set := make(harness.CapabilitySet, len(caps))
		for _, x := range caps {
			set[harness.Capability(x)] = struct{}{}
		}
		if harness.EnforceCeiling(c.DriverID, auth, set) != nil {
			return false
		}
		c.Remote = true
		return true
	}
	var valid []Route
	seen := map[[2]string]bool{}
	for _, c := range cands {
		c = withEffective(reg, c)
		if !capable(&c) {
			continue
		}
		// One candidate per (driver, effective model): a fallback that runs on the
		// same model as a configured route is that route, not another one.
		k := [2]string{c.DriverID, c.Model}
		if c.Effective != "" {
			k[1] = "=" + c.Effective
		}
		if seen[k] {
			continue
		}
		seen[k] = true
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
	configuredFirst := func(list []Route) []Route {
		var conf, rest []Route
		for _, c := range list {
			if c.Configured {
				conf = append(conf, c)
			} else {
				rest = append(rest, c)
			}
		}
		return append(conf, rest...)
	}
	if avoid == nil {
		var conf []Route
		for _, c := range valid {
			if c.Configured {
				conf = append(conf, c)
			}
		}
		if len(conf) > 0 {
			return pick(conf), true, nil
		}
		return pick(valid), true, nil
	}
	b := *avoid
	if b.Effective == "" {
		b = withEffective(reg, b)
	}
	var otherDriver, otherModel []Route
	for _, c := range valid {
		switch {
		case !c.sameDriver(b):
			otherDriver = append(otherDriver, c)
		case c.independentOf(b):
			otherModel = append(otherModel, c)
		}
	}
	switch {
	case len(otherDriver) > 0:
		return pick(configuredFirst(otherDriver)), true, nil
	case len(otherModel) > 0:
		return pick(configuredFirst(otherModel)), true, nil
	}
	// No demonstrably independent route: keep the explicit configured route(s).
	var conf []Route
	for _, c := range valid {
		if c.Configured {
			conf = append(conf, c)
		}
	}
	if len(conf) > 0 {
		return pick(conf), false, nil
	}
	return pick(valid), false, nil
}
