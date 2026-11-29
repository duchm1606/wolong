package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestVersionCommand(t *testing.T) {
	for _, arg := range []string{"version", "--version", "-v"} {
		var out, errBuf bytes.Buffer
		code := Run([]string{arg}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("%s exit=%d stderr=%s", arg, code, errBuf.String())
		}
		if !strings.HasPrefix(out.String(), "wolong ") {
			t.Fatalf("%s unexpected output: %q", arg, out.String())
		}
	}
}

// --harness-timeout is the bound of every seat the runner runs: the compiled
// daemon with --harness-timeout 300ms kills a hanging builder's whole process
// tree (its grandchild included) within 2s and records the failure as a
// seat_timeout on the task's tail. Before, the runner ignored the flag and the
// seat ran to the runner's own 30 minute default.
func TestCompiledHarnessTimeoutKillsAHangingSeat(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FIXTURE_BUILD", "hang")
	t.Setenv("FIXTURE_PIDFILE", pidFile)
	s := startM7Stack(t, false, func(s *m5Stack, fixture string) []string {
		return []string{"--claude-bin", fixture, "--codex-bin", fixture, "--repo", s.repo, "--verify-cmd", "ls plain.txt", "--harness-timeout", "300ms"}
	})
	s.configure()
	taskID, gate := s.ingest("E2E-HT", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)

	var seatPID, childPID int
	s.waitFor("the builder seat to be running", 45*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		f := strings.Fields(string(b))
		if err != nil || len(f) != 2 {
			return false
		}
		seatPID, _ = strconv.Atoi(f[0])
		childPID, _ = strconv.Atoi(f[1])
		return seatPID > 0 && childPID > 0
	})
	seen := time.Now()
	for _, pid := range []int{seatPID, childPID} {
		for pidAlive(pid) {
			if time.Since(seen) > 2*time.Second {
				t.Fatalf("process %d still alive %s after the seat started: --harness-timeout 300ms was not enforced", pid, time.Since(seen))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	s.waitFor("the seat_timeout on the tail", 20*time.Second, func() bool {
		return strings.Contains(s.tail(taskID), "seat_timeout")
	})
}

// --harness-timeout 0 (endless wall-clock) with --harness-idle-timeout 300ms
// kills a silent hanging seat's whole process tree within 2s as seat_timeout.
func TestCompiledIdleTimeoutKillsASilentSeat(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pids")
	t.Setenv("FIXTURE_BUILD", "hang")
	t.Setenv("FIXTURE_PIDFILE", pidFile)
	s := startM7Stack(t, false, func(s *m5Stack, fixture string) []string {
		return []string{"--claude-bin", fixture, "--codex-bin", fixture, "--repo", s.repo, "--verify-cmd", "ls plain.txt",
			"--harness-timeout", "0", "--harness-idle-timeout", "300ms", "--seat-warn-after", "0"}
	})
	s.configure()
	taskID, gate := s.ingest("E2E-IDLE", "plain change")
	s.run(s.human("decide", gate, "--choice", "grant_write")...)

	var seatPID, childPID int
	s.waitFor("the builder seat to be running", 45*time.Second, func() bool {
		b, err := os.ReadFile(pidFile)
		f := strings.Fields(string(b))
		if err != nil || len(f) != 2 {
			return false
		}
		seatPID, _ = strconv.Atoi(f[0])
		childPID, _ = strconv.Atoi(f[1])
		return seatPID > 0 && childPID > 0
	})
	seen := time.Now()
	for _, pid := range []int{seatPID, childPID} {
		for pidAlive(pid) {
			if time.Since(seen) > 2*time.Second {
				t.Fatalf("process %d still alive %s after the seat started: --harness-idle-timeout 300ms was not enforced", pid, time.Since(seen))
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	s.waitFor("the seat_timeout on the tail", 20*time.Second, func() bool {
		return strings.Contains(s.tail(taskID), "seat_timeout")
	})
}
