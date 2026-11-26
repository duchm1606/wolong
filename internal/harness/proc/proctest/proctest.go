// Package proctest is test support: a fake agent CLI that is the test binary
// itself, re-executed. A driver test sets its BinaryPath to os.Args[0] and
// calls MaybeRunFake first thing in TestMain, so no real claude, codex or
// devin binary, and no network, is ever involved.
package proctest

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Environment variables that steer the fake (they travel in the child env).
const (
	EnvFake     = "WOLONG_FAKE_CLI"      // "1": this process is the fake CLI
	EnvRecord   = "WOLONG_FAKE_RECORD"   // file the fake writes its Record to
	EnvBehavior = "WOLONG_FAKE_BEHAVIOR" // see Behavior*
	EnvPIDFile  = "WOLONG_FAKE_PIDFILE"  // grandchild pid is written here
)

// Behaviors of the fake.
const (
	BehaviorOK         = "ok"         // print a line, exit 0
	BehaviorFail       = "fail"       // print to stderr, exit 3
	BehaviorHang       = "hang"       // sleep until killed
	BehaviorGrandchild = "grandchild" // start a sleeping grandchild, then sleep until killed
	BehaviorFlood      = "flood"      // print far more than any output limit
	BehaviorSleeper    = "sleeper"
)

// Record is what the fake observed about how it was launched.
type Record struct {
	Args  []string
	Dir   string
	Stdin string
	Env   map[string]string
}

// MaybeRunFake turns this process into the fake CLI when EnvFake is set, and
// returns immediately (doing nothing) otherwise. Call it first in TestMain.
func MaybeRunFake() {
	if os.Getenv(EnvFake) != "1" {
		return
	}
	if os.Getenv(EnvBehavior) == BehaviorSleeper {
		time.Sleep(10 * time.Minute)
		os.Exit(0)
	}
	rec := Record{Args: os.Args[1:], Env: map[string]string{}}
	rec.Dir, _ = os.Getwd()
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			rec.Env[k] = v
		}
	}
	if fi, err := os.Stdin.Stat(); err == nil && fi.Mode()&os.ModeCharDevice == 0 {
		b, _ := io.ReadAll(os.Stdin)
		rec.Stdin = string(b)
	}
	if path := os.Getenv(EnvRecord); path != "" {
		b, _ := json.Marshal(rec)
		_ = os.WriteFile(path, b, 0o600)
	}
	switch os.Getenv(EnvBehavior) {
	case BehaviorFail:
		os.Stderr.WriteString("fake failure\n")
		os.Exit(3)
	case BehaviorHang:
		time.Sleep(10 * time.Minute)
	case BehaviorGrandchild:
		gc := exec.Command(os.Args[0])
		gc.Env = append(os.Environ(), EnvBehavior+"="+BehaviorSleeper)
		if err := gc.Start(); err == nil {
			if p := os.Getenv(EnvPIDFile); p != "" {
				_ = os.WriteFile(p, []byte(strconv.Itoa(gc.Process.Pid)), 0o600)
			}
		}
		time.Sleep(10 * time.Minute)
	case BehaviorFlood:
		line := strings.Repeat("x", 1023) + "\n"
		for i := 0; i < 256; i++ {
			os.Stdout.WriteString(line)
		}
		os.Stdout.WriteString("TAIL-MARKER\n")
	default:
		os.Stdout.WriteString("fake-ok\n")
	}
	os.Exit(0)
}

// Env returns the fake's steering environment for a record file, plus any extras.
func Env(dir string, behavior string) map[string]string {
	return map[string]string{
		EnvFake:     "1",
		EnvBehavior: behavior,
		EnvRecord:   filepath.Join(dir, "record.json"),
		EnvPIDFile:  filepath.Join(dir, "grandchild.pid"),
	}
}

// ReadRecord loads the fake's Record from a directory used with Env.
func ReadRecord(t testing.TB, dir string) Record {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "record.json"))
	if err != nil {
		t.Fatalf("the fake CLI never recorded a launch: %v", err)
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	return r
}

// WaitGrandchild returns the pid of the fake's grandchild once it is running.
func WaitGrandchild(t testing.TB, dir string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(filepath.Join(dir, "grandchild.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				return pid
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the fake's grandchild never started")
	return 0
}

// Gone polls until pid no longer names a living, un-reaped process.
func Gone(pid int) bool {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		st := strings.TrimSpace(string(out))
		if err != nil || st == "" || strings.HasPrefix(st, "Z") {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}
