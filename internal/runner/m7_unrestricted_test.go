package runner

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/harness"
)

// roleArgs launches the fixture as a builder for the builder role and as a
// read-only seat for every other role, whatever the driver claims to enforce.
func roleArgs(s harness.SeatSpec) []string {
	if s.Role == RoleBuilder {
		return []string{"exec", "--color", "never", "-C", s.Workdir, "-"}
	}
	return []string{"-p", "--output-format", "text"}
}

func driverWith(id string, caps ...harness.Capability) *fixtureDriver {
	return &fixtureDriver{id: id, env: map[string]string{}, caps: harness.NewCapabilitySet(caps...), args: roleArgs}
}

func registryOf(t *testing.T, ds ...*fixtureDriver) *harness.Registry {
	t.Helper()
	reg := harness.NewRegistry()
	for _, d := range ds {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	return reg
}

func isEmptyAuthority(a harness.Authority) bool {
	return !a.ReadOnly && len(a.WriteScope) == 0 && len(a.ToolAllowlist) == 0
}

// With unrestricted builders a driver that cannot confine writes to a scope is
// admitted as the builder and runs end to end, with no authority asked of it,
// while every scout and verifier stays mechanically read-only.
func TestUnrestrictedBuildersAdmitADriverWithoutWriteScope(t *testing.T) {
	only := driverWith("claude-code", harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume)
	g := newRig(t, func(c *Config) {
		c.Registry = registryOf(t, only)
		c.UnrestrictedBuilders = true
	})
	g.rule("risky", "danger*", "builder_verifier")
	task := g.task("UR-1", "danger zone change")
	scoutTask, _ := g.gatedTask("UR-2")

	g.step(func() bool { return g.status(task) == "done" && g.scouted(scoutTask)() })

	var builders, readers int
	for _, s := range only.launched() {
		switch s.Role {
		case RoleBuilder:
			builders++
			if !isEmptyAuthority(s.Authority) {
				t.Errorf("an unrestricted builder asks for an authority: %+v", s.Authority)
			}
			if s.Workdir != filepath.Join(g.root, task) {
				t.Errorf("builder workdir %q: it must still work in the task's worktree", s.Workdir)
			}
		default:
			readers++
			if !s.Authority.ReadOnly || len(s.Authority.WriteScope) != 0 {
				t.Errorf("%s (%s) must stay read-only: %+v", s.SeatID, s.Role, s.Authority)
			}
		}
	}
	if builders != 1 || readers != 2 { // the builder, the verifier of the risky change, the scout
		t.Fatalf("builders %d readers %d: %+v", builders, readers, only.launched())
	}
	if got := g.str(`SELECT topology_shape FROM tasks WHERE task_id=?`, task); got != "builder_verifier" {
		t.Fatalf("topology = %q", got)
	}
	// the work is still the runner's to verify: a commit and a fact it observed itself
	head := runGit(t, filepath.Join(g.root, task), "rev-parse", "HEAD")
	if got := g.str(`SELECT commit_sha FROM task_facts WHERE task_id=? AND verify_exit_code=0`, task); got != head {
		t.Fatalf("fact commit %s, worktree HEAD %s", got, head)
	}
}

// A driver that claims nothing at all can still build when builders are
// unrestricted; it is never a candidate for a read-only role.
func TestUnrestrictedBuildersAdmitADriverThatClaimsNothing(t *testing.T) {
	bare := driverWith("bare")
	g := newRig(t, func(c *Config) {
		c.Registry = registryOf(t, bare)
		c.UnrestrictedBuilders = true
	})
	// Core admits a seat against its own registry (one registry in a daemon): a
	// driver of no capabilities is registered there too, so its ceiling is real.
	if err := g.env.Reg.Register(bare); err != nil {
		t.Fatal(err)
	}
	// ...and the host row is what Core admits against (what the host advertised):
	// refresh it from that registry, as a restarted daemon does.
	if err := g.env.E.RegisterHost(context.Background(), "host_local", "local", 4, 8); err != nil {
		t.Fatal(err)
	}
	task := g.task("UR-3", "plain change")
	scoutTask, _ := g.gatedTask("UR-4")

	g.step(func() bool { return g.status(task) == "done" })

	if ls := bare.launched(); len(ls) != 1 || ls[0].Role != RoleBuilder || !isEmptyAuthority(ls[0].Authority) {
		t.Fatalf("launches: %+v", ls)
	}
	// nothing can enforce read-only here, so the scout is not run on it
	g.step(func() bool { return true })
	if n := g.count(`SELECT COUNT(*) FROM seat_slots WHERE task_id=? AND seat_id='scout'`, scoutTask); n != 0 {
		t.Fatalf("a scout ran on a driver that cannot enforce read-only")
	}
	if got := g.events(scoutTask, "seat.activity.no_route"); len(got) == 0 {
		t.Fatalf("no_route not said for the scout: %v", g.events(scoutTask, "seat.activity."))
	}
}

// Without the opt-in the ceiling still holds: a driver that cannot confine
// writes is never the builder, however the runner is configured otherwise.
func TestBuildersStayWriteScopedWithoutTheOptIn(t *testing.T) {
	only := driverWith("claude-code", harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume)
	g := newRig(t, func(c *Config) { c.Registry = registryOf(t, only) })
	task := g.task("UR-5", "plain change")

	for i := 0; i < 4; i++ {
		g.step(func() bool { return true })
	}
	if ls := only.launched(); len(ls) != 0 {
		t.Fatalf("a driver that cannot enforce a write scope built: %+v", ls)
	}
	if g.status(task) != "active" {
		t.Fatalf("status = %q", g.status(task))
	}
	if got := g.events(task, "seat.activity.no_route"); len(got) == 0 || !strings.Contains(got[0], "no registered harness can enforce") {
		t.Fatalf("the refusal is not on the tail: %v", got)
	}

	// and a write-scoped driver keeps getting exactly the worktree as its scope
	scoped := driverWith("codex", harness.CapEnforceReadOnly, harness.CapEnforceWriteScope)
	g2 := newRig(t, func(c *Config) { c.Registry = registryOf(t, scoped) })
	task2 := g2.task("UR-6", "plain change")
	g2.step(func() bool { return g2.status(task2) == "done" })
	wt := filepath.Join(g2.root, task2)
	if ls := scoped.launched(); len(ls) != 1 || len(ls[0].Authority.WriteScope) != 1 || ls[0].Authority.WriteScope[0] != wt || isEmptyAuthority(ls[0].Authority) {
		t.Fatalf("launch: %+v", ls)
	}
}

// With the opt-in a write-scope-capable driver is ALSO asked for nothing: the
// operator chose a builder with the host user's full permissions.
func TestUnrestrictedBuildersAskEvenAScopeCapableDriverForNoAuthority(t *testing.T) {
	scoped := driverWith("codex", harness.CapEnforceReadOnly, harness.CapEnforceWriteScope)
	g := newRig(t, func(c *Config) {
		c.Registry = registryOf(t, scoped)
		c.UnrestrictedBuilders = true
	})
	task := g.task("UR-7", "plain change")
	g.step(func() bool { return g.status(task) == "done" })
	if ls := scoped.launched(); len(ls) != 1 || ls[0].Role != RoleBuilder || !isEmptyAuthority(ls[0].Authority) {
		t.Fatalf("launches: %+v", ls)
	}
}
