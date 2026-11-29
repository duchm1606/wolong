package proc

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

func TestIdleTimeoutKillsSilentProcess(t *testing.T) {
	s, err := Start(context.Background(), Config{
		Path:        "/bin/sh",
		Args:        []string{"-c", "sleep 10"},
		IdleTimeout: 200 * time.Millisecond,
		Grace:       100 * time.Millisecond,
		KillWait:    time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	werr := s.Wait(context.Background())
	if !errors.Is(werr, ErrIdleTimeout) || !errors.Is(werr, ErrTimeout) {
		t.Fatalf("Wait = %v, want ErrIdleTimeout (wrapping ErrTimeout)", werr)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("took %s to idle-timeout a silent process", elapsed)
	}
}

func TestIdleTimeoutAllowsActiveProcessPastIdleDuration(t *testing.T) {
	// Emits a line every 80ms for ~560ms, more than 2x IdleTimeout=250ms, with
	// wall-clock Timeout=0 (endless). Must finish cleanly without timing out.
	s, err := Start(context.Background(), Config{
		Path:        "/bin/sh",
		Args:        []string{"-c", "i=0; while [ $i -lt 7 ]; do echo tick-$i; sleep 0.08; i=$((i+1)); done"},
		Timeout:     0,
		IdleTimeout: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if werr := s.Wait(context.Background()); werr != nil {
		t.Fatalf("active process should not idle-timeout: %v\noutput:\n%s", werr, s.Output())
	}
}

func TestTouchResetsIdleTimeoutForCustomStdout(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	s, err := Start(context.Background(), Config{
		Path:        "/bin/sh",
		Args:        []string{"-c", "sleep 10"},
		Stdout:      w,
		IdleTimeout: 250 * time.Millisecond,
		Grace:       100 * time.Millisecond,
		KillWait:    time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Keep touching for 450ms (> IdleTimeout): must stay alive.
	for i := 0; i < 6; i++ {
		time.Sleep(75 * time.Millisecond)
		if s.PID() == 0 {
			t.Fatalf("session died at tick %d despite Touch()", i)
		}
		s.Touch()
	}
	// Stop touching: must idle-timeout shortly after.
	werr := s.Wait(context.Background())
	if !errors.Is(werr, ErrIdleTimeout) {
		t.Fatalf("Wait after stopping Touch = %v, want ErrIdleTimeout", werr)
	}
}
