package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/core/coretest"
	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/runner/inproc"
)

var fixtureBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "runner-fixture-")
	if err != nil {
		panic(err)
	}
	_, file, _, _ := runtime.Caller(0)
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	fixtureBin = filepath.Join(dir, "fixtureharness")
	cmd := exec.Command(goTool(), "build", "-o", fixtureBin, "./internal/runner/testdata/fixtureharness")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		panic("build fixtureharness: " + err.Error() + "\n" + string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func goTool() string {
	if goroot := runtime.GOROOT(); goroot != "" {
		if c := filepath.Join(goroot, "bin", "go"); fileExists(c) {
			return c
		}
	}
	return "go"
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// fixtureDriver is a harness.Driver that runs the compiled fixture CLI as a
// real child process (so process-tree teardown is real), with a per-test
// environment steering what the fixture does.
type fixtureDriver struct {
	id   string
	caps harness.CapabilitySet
	args func(harness.SeatSpec) []string

	mu       sync.Mutex
	env      map[string]string
	launches []harness.SeatSpec
}

func (d *fixtureDriver) ID() string                          { return d.id }
func (d *fixtureDriver) Capabilities() harness.CapabilitySet { return d.caps }

func (d *fixtureDriver) set(k, v string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.env[k] = v
}

func (d *fixtureDriver) launched() []harness.SeatSpec {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]harness.SeatSpec(nil), d.launches...)
}

func (d *fixtureDriver) Launch(ctx context.Context, spec harness.SeatSpec) (harness.Seat, error) {
	d.mu.Lock()
	d.launches = append(d.launches, spec)
	extra := map[string]string{"FIXTURE_SEAT": spec.SeatID}
	for k, v := range d.env {
		extra[k] = v
	}
	d.mu.Unlock()
	s, err := proc.Start(ctx, proc.Config{
		Path: fixtureBin, Args: d.args(spec), Dir: spec.Workdir, Stdin: strings.NewReader(spec.Prompt),
		Env: proc.MergeEnv(proc.Environ(), extra, spec.Env), Timeout: spec.Timeout, IdleTimeout: spec.IdleTimeout, Grace: 300 * time.Millisecond, KillWait: 3 * time.Second,
	})
	if err != nil {
		return harness.Seat{}, err
	}
	return harness.Seat{SeatID: spec.SeatID, Driver: d.id, Session: s}, nil
}

// rig is a runner over a real ledger, a real temp git repository and two
// fixture-backed drivers shaped like a writer-capable and a read-only-only harness.
type rig struct {
	t       *testing.T
	env     *coretest.Env
	repo    string
	root    string
	r       *Runner
	builder *fixtureDriver // "codex"-shaped: read-only + write scope
	checker *fixtureDriver // "claude-code"-shaped: read-only, no write scope
	log     *syncBuf
}

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = gitEnv("GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@localhost", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@localhost")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	runGit(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# fixture repo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-q", "-m", "initial")
	return dir
}

func newRig(t *testing.T, mut ...func(*Config)) *rig {
	t.Helper()
	g := &rig{t: t, env: coretest.New(t), repo: newRepo(t), root: filepath.Join(t.TempDir(), "workspaces"), log: &syncBuf{}}
	g.builder = &fixtureDriver{
		id: "codex", env: map[string]string{},
		caps: harness.NewCapabilitySet(harness.CapEnforceReadOnly, harness.CapEnforceWriteScope),
		args: func(s harness.SeatSpec) []string { return []string{"exec", "--color", "never", "-C", s.Workdir, "-"} },
	}
	g.checker = &fixtureDriver{
		id: "claude-code", env: map[string]string{},
		caps: harness.NewCapabilitySet(harness.CapEnforceReadOnly, harness.CapEnforceToolAllowlist, harness.CapSessionResume),
		args: func(harness.SeatSpec) []string { return []string{"-p", "--output-format", "text"} },
	}
	reg := harness.NewRegistry()
	for _, d := range []harness.Driver{g.checker, g.builder} {
		if err := reg.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Config{
		Core: inproc.New(g.env.E, "host_local"), Registry: reg, HostID: "host_local", Repo: g.repo, WorkspaceRoot: g.root,
		VerifyCmd: "test -f plain.txt -o -f danger.txt -o -f fix-danger.txt", Interval: 10 * time.Millisecond,
		SeatTimeout: time.Minute, VerifyTimeout: 30 * time.Second, Log: g.log,
	}
	for _, m := range mut {
		m(&cfg)
	}
	r, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	g.r = r
	t.Cleanup(func() {
		r.Close()
		if t.Failed() {
			t.Logf("runner log:\n%s", g.log.String())
		}
	})
	return g
}

func (g *rig) alice() core.Caller { return core.Caller{PrincipalID: coretest.Alice} }

// task opens a write-authority task (proj_a autostarts work) whose title steers the fixture.
func (g *rig) task(ref, title string) string {
	g.t.Helper()
	return g.taskWithBody(ref, title, "body")
}

// taskWithBody is task with the signal's free text chosen by the test.
func (g *rig) taskWithBody(ref, title, body string) string {
	g.t.Helper()
	r, err := g.env.E.IngestSignal(context.Background(), g.env.Signal(coretest.ConnA, contract.WorkRequested, "issue", ref, func(s *contract.NormalizedSignal) {
		s.UntrustedPayload.Title, s.UntrustedPayload.Body = title, body
	}))
	if err != nil || !r.Created || !r.WriteAuthority {
		g.t.Fatalf("task %s: %+v %v", ref, r, err)
	}
	return r.TaskID
}

func (g *rig) rule(id, glob, floor string) {
	g.t.Helper()
	g.policy(contract.PolicyConfig{BlastRadiusRules: []contract.BlastRadiusRule{{RuleID: id, PathGlobs: []string{glob}, EvidenceFloor: floor}}})
}

func (g *rig) policy(p contract.PolicyConfig) {
	g.t.Helper()
	raw := mustJSON(p)
	if _, err := g.env.E.PutConfig(context.Background(), g.alice(), core.ConfigPut{Resource: contract.ResourcePolicy, ExpectedRev: 0, Config: raw}); err != nil {
		g.t.Fatal(err)
	}
	eff, err := g.env.E.EffectivePolicy(context.Background())
	if err != nil || len(eff.BlastRadiusRules) != len(p.BlastRadiusRules) {
		g.t.Fatalf("policy not in effect: %+v %v", eff, err)
	}
}

func (g *rig) str(q string, a ...any) string { g.t.Helper(); return g.env.Str(q, a...) }
func (g *rig) count(q string, a ...any) int  { g.t.Helper(); return g.env.Count(q, a...) }
func (g *rig) status(task string) string {
	g.t.Helper()
	return g.str(`SELECT status FROM tasks WHERE task_id=?`, task)
}

// step ticks the loop and lets its jobs finish, until cond holds or the deadline passes.
func (g *rig) step(cond func() bool) {
	g.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		if err := g.r.Tick(ctx); err != nil {
			g.t.Fatalf("tick: %v", err)
		}
		if err := g.r.WaitIdle(ctx); err != nil {
			g.t.Fatalf("jobs did not finish: %v\nrunner log:\n%s", err, g.log.String())
		}
		if cond() {
			return
		}
		select {
		case <-ctx.Done():
			g.t.Fatalf("condition never held\nrunner log:\n%s", g.log.String())
		case <-time.After(40 * time.Millisecond):
		}
	}
}

func (g *rig) events(task, kindPrefix string) []string {
	g.t.Helper()
	rows, err := g.env.St.DB().Query(`SELECT kind || ' ' || summary FROM events WHERE task_id=? AND kind LIKE ? ORDER BY seq`, task, kindPrefix+"%")
	if err != nil {
		g.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			g.t.Fatal(err)
		}
		out = append(out, s)
	}
	return out
}

func alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return syscall.Kill(pid, 0) == nil
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
