package proc_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/harness/proc"
	"github.com/duchoang/wolong/internal/harness/proc/proctest"
)

func TestMain(m *testing.M) {
	proctest.MaybeRunFake()
	os.Exit(m.Run())
}

func cfg(t *testing.T, behavior string) (proc.Config, string) {
	t.Helper()
	dir := t.TempDir()
	return proc.Config{
		Path: os.Args[0], Args: []string{"--flag", "value"}, Dir: dir,
		Env:   proc.MergeEnv(os.Environ(), proctest.Env(dir, behavior)),
		Grace: 200 * time.Millisecond, KillWait: 5 * time.Second,
	}, dir
}

func TestRunsToCleanExitCapturingOutputAndInputs(t *testing.T) {
	c, dir := cfg(t, proctest.BehaviorOK)
	c.Stdin = strings.NewReader("the prompt")
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if s.PID() <= 0 {
		t.Fatal("a running session has a pid")
	}
	if err := s.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if s.PID() != 0 {
		t.Fatal("an ended session has no pid")
	}
	if !strings.Contains(s.Output(), "fake-ok") {
		t.Fatalf("output %q", s.Output())
	}
	r := proctest.ReadRecord(t, dir)
	if r.Stdin != "the prompt" || r.Args[0] != "--flag" || r.Args[1] != "value" {
		t.Fatalf("%+v", r)
	}
	if got, _ := os.Stat(r.Dir); got == nil {
		t.Fatalf("workdir %q", r.Dir)
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("stopping an ended session is a no-op: %v", err)
	}
}

func TestNonZeroExitIsAnError(t *testing.T) {
	c, _ := cfg(t, proctest.BehaviorFail)
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(context.Background()); err == nil || errors.Is(err, proc.ErrTimeout) {
		t.Fatalf("a failing child must fail Wait: %v", err)
	}
	if !strings.Contains(s.Output(), "fake failure") {
		t.Fatalf("stderr is captured: %q", s.Output())
	}
}

func TestStartErrorNamesNoEnvValue(t *testing.T) {
	_, err := proc.Start(context.Background(), proc.Config{Path: "/nonexistent/cli", Env: []string{"SECRET_TOKEN=hunter2"}})
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Fatalf("%v", err)
	}
	if _, err := proc.Start(context.Background(), proc.Config{}); err == nil {
		t.Fatal("an empty path must be rejected")
	}
}

func TestOutputIsBoundedKeepingTheNewestBytes(t *testing.T) {
	c, _ := cfg(t, proctest.BehaviorFlood)
	c.OutputLimit = 2048
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	out := s.Output()
	if len(out) > 2048+len("[earlier output truncated]\n") || !strings.HasSuffix(out, "TAIL-MARKER\n") || !strings.HasPrefix(out, "[earlier output truncated]") {
		t.Fatalf("len %d, head %.40q, tail %.20q", len(out), out, out[len(out)-20:])
	}
}

func TestWaitContextEndLeavesSessionRunning(t *testing.T) {
	c, _ := cfg(t, proctest.BehaviorHang)
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Wait(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	if s.PID() == 0 {
		t.Fatal("Wait's ctx ending must not stop the session")
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestStopKillsTheWholeProcessGroupIncludingGrandchildren(t *testing.T) {
	c, dir := cfg(t, proctest.BehaviorGrandchild)
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := s.PID()
	if err := s.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived Stop", leader, gc)
	}
	if err := s.Wait(context.Background()); err != nil {
		t.Fatalf("a Stop-ended session ends cleanly: %v", err)
	}
	if err := s.Stop(context.Background()); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
}

func TestTimeoutKillsTheWholeProcessGroupIncludingGrandchildren(t *testing.T) {
	c, dir := cfg(t, proctest.BehaviorGrandchild)
	c.Timeout = 600 * time.Millisecond
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := s.PID()
	err = s.Wait(context.Background())
	if !errors.Is(err, proc.ErrTimeout) || !s.TimedOut() {
		t.Fatalf("want ErrTimeout, got %v", err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived the timeout", leader, gc)
	}
}

func TestCancelledLaunchContextKillsTheTree(t *testing.T) {
	c, dir := cfg(t, proctest.BehaviorGrandchild)
	ctx, cancel := context.WithCancel(context.Background())
	s, err := proc.Start(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	gc := proctest.WaitGrandchild(t, dir)
	leader := s.PID()
	cancel()
	err = s.Wait(context.Background())
	if err == nil || errors.Is(err, proc.ErrTimeout) {
		t.Fatalf("a cancelled session is not a timeout and not clean: %v", err)
	}
	if !proctest.Gone(leader) || !proctest.Gone(gc) {
		t.Fatalf("leader %d or grandchild %d survived cancel", leader, gc)
	}
}

func TestConcurrentOutputAndStopAreRaceFree(t *testing.T) {
	c, _ := cfg(t, proctest.BehaviorFlood)
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Output()
			_ = s.PID()
			_ = s.Stop(context.Background())
			_ = s.Wait(context.Background())
		}()
	}
	wg.Wait()
}

func TestMergeEnvLayersLaterWinsAndIsSorted(t *testing.T) {
	got := proc.MergeEnv([]string{"B=1", "A=base", "junk"}, map[string]string{"A": "layer1", "C": "3"}, map[string]string{"A": "layer2", "": "x", "BAD=KEY": "y"})
	want := []string{"A=layer2", "B=1", "C=3"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%v", got)
	}
}

func TestDeniedFlagMatchesBareAndEqualsForms(t *testing.T) {
	if got := proc.DeniedFlag([]string{"--ok", "--permission-mode=plan", "x"}, "--permission-mode", "-s"); got != "--permission-mode" {
		t.Fatalf("%q", got)
	}
	if got := proc.DeniedFlag([]string{"-s", "read-only"}, "-s"); got != "-s" {
		t.Fatalf("%q", got)
	}
	if got := proc.DeniedFlag([]string{"--model-extra", "-xs", "value=-s", "-", "--sandbox"}, "--model", "-s"); got != "" {
		t.Fatalf("near-misses must not match: %q", got)
	}
}

// A short flag also matches its attached forms, which a command line parser
// reads exactly like the detached one.
func TestDeniedFlagCatchesAttachedShortForms(t *testing.T) {
	for _, tc := range []struct {
		arg    string
		denied []string
		want   string
	}{
		{"-sdanger-full-access", []string{"-s", "-c"}, "-s"},
		{"-s=danger-full-access", []string{"-s", "-c"}, "-s"},
		{"-csandbox_mode=danger-full-access", []string{"-s", "-c"}, "-c"},
		{"-c=sandbox_mode=x", []string{"-c"}, "-c"},
		{"-rabc", []string{"--model", "-r"}, "-r"},
		{"-s", []string{"-s"}, "-s"},
		{"-sdanger-full-access", []string{"--sandbox"}, ""}, // -s is not denied here
		{"--sandbox=read-only", []string{"-s"}, ""},         // a long flag is never a short one
	} {
		if got := proc.DeniedFlag([]string{"--ok", tc.arg}, tc.denied...); got != tc.want {
			t.Errorf("%q denied %v: got %q want %q", tc.arg, tc.denied, got, tc.want)
		}
	}
}

// A seat runs an untrusted agent that can read its environment: control-plane
// credentials in the daemon's environment must not be inherited, while an
// explicit BaseEnv / spec.Env layer is still honoured.
func TestInheritedEnvironStripsControlPlaneCredentials(t *testing.T) {
	t.Setenv("WOLONG_TOKEN", "operator-secret")
	t.Setenv("WOLONG_CONNECTOR_TOKEN", "connector-secret")
	t.Setenv("WOLONG_HOST_TOKEN", "host-secret")
	t.Setenv("WOLONG_API", "http://127.0.0.1:1")
	t.Setenv("UNRELATED_KEEP", "kept")
	env := proc.Environ()
	for _, kv := range env {
		if strings.HasPrefix(kv, "WOLONG_") {
			t.Fatalf("a control-plane variable was inherited: %s", strings.SplitN(kv, "=", 2)[0])
		}
	}
	if !strings.Contains(strings.Join(env, "\n"), "UNRELATED_KEEP=kept") {
		t.Fatal("ordinary variables are still inherited")
	}

	// end to end: the child never sees WOLONG_TOKEN, but an explicit layer can pass one
	c, dir := cfg(t, proctest.BehaviorOK)
	c.Env = proc.MergeEnv(proc.Environ(), proctest.Env(dir, proctest.BehaviorOK), map[string]string{"WOLONG_HOST_TOKEN": "explicit"})
	s, err := proc.Start(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := proctest.ReadRecord(t, dir)
	seen := r.Env
	if _, ok := seen["WOLONG_TOKEN"]; ok {
		t.Fatal("the child inherited WOLONG_TOKEN")
	}
	if _, ok := seen["WOLONG_CONNECTOR_TOKEN"]; ok {
		t.Fatal("the child inherited WOLONG_CONNECTOR_TOKEN")
	}
	if seen["WOLONG_HOST_TOKEN"] != "explicit" {
		t.Fatalf("an explicitly passed variable must reach the child: %q", seen["WOLONG_HOST_TOKEN"])
	}
}

func TestResolveInsideKeepsScopeInsideWorkdir(t *testing.T) {
	root, err := proc.ResolveWorkdir(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(root+"/a/b", 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, root+"/escape"); err != nil {
		t.Fatal(err)
	}
	if got, err := proc.ResolveInside(root, "a/b"); err != nil || got != root+"/a/b" {
		t.Fatalf("%q %v", got, err)
	}
	if got, err := proc.ResolveInside(root, root); err != nil || got != root {
		t.Fatalf("the workdir itself is inside itself: %q %v", got, err)
	}
	for _, bad := range []string{"../x", "escape", outside, "missing", ""} {
		if got, err := proc.ResolveInside(root, bad); err == nil {
			t.Fatalf("%q must be rejected, got %q", bad, got)
		}
	}
	if _, err := proc.ResolveWorkdir(""); err == nil {
		t.Fatal("empty workdir")
	}
	if _, err := proc.ResolveWorkdir(root + "/nope"); err == nil {
		t.Fatal("missing workdir")
	}
}
