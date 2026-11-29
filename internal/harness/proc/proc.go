// Package proc is the shared process runner behind the live harness drivers.
// It starts one child in a process group of its own, captures its output in a
// bounded buffer, and guarantees that Stop, a timeout or a cancelled launch
// context tears down the whole process tree, grandchildren included.
//
// It is deliberately vendor-agnostic: it knows nothing about claude, codex or
// devin, only about argv, a directory, an environment and a deadline.
package proc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/lifecycle"
)

// Defaults of the teardown timings.
const (
	DefaultOutputLimit = 64 << 10
	DefaultGrace       = 2 * time.Second
	DefaultKillWait    = 5 * time.Second
)

// ErrTimeout is returned by Wait when the session's deadline ended it.
var ErrTimeout = errors.New("proc: session timed out")

// ErrIdleTimeout is returned by Wait when the session produced no output for
// IdleTimeout. It wraps ErrTimeout so callers checking errors.Is(err, ErrTimeout)
// classify both under timeout handling.
var ErrIdleTimeout = fmt.Errorf("%w (no output)", ErrTimeout)

// Config describes one child process.
type Config struct {
	// Path is the executable and Args its arguments (without argv[0]).
	Path string
	Args []string
	// Dir is the child's working directory.
	Dir string
	// Env is the complete child environment (KEY=value). Values are never
	// logged or included in any error this package returns.
	Env []string
	// Stdin, when non-nil, is the child's stdin. A non-file reader is copied to
	// it and then closed. An *os.File (typically the read end of an os.Pipe a
	// driver keeps the write end of, for a duplex protocol) is handed to the
	// child directly and is closed by Start once the child holds it, whether or
	// not the start succeeded.
	Stdin io.Reader
	// Stdout, when non-nil, receives the child's stdout instead of the capture
	// buffer (stderr is always captured). An *os.File is handled like Stdin: it
	// is the child's own descriptor and Start closes the parent's copy.
	Stdout io.Writer
	// Timeout bounds the whole session; 0 means no wall-clock deadline.
	Timeout time.Duration
	// IdleTimeout bounds how long the session may produce no output before its
	// process tree is killed; 0 means no idle deadline. Every byte written to
	// captured output (or Touch() for a driver using a custom Stdout pipe) resets
	// the timer.
	IdleTimeout time.Duration
	// OutputLimit bounds the captured output in bytes (0: DefaultOutputLimit).
	// Only the newest bytes are kept.
	OutputLimit int
	// Grace is how long the tree gets to exit after SIGTERM before SIGKILL
	// (0: DefaultGrace); KillWait is how long to wait for it to be gone
	// (0: DefaultKillWait).
	Grace, KillWait time.Duration
}

// Session is a running child. It implements harness.Session.
type Session struct {
	cmd *exec.Cmd
	out *ring
	cfg Config

	done chan struct{} // closed once the child has been reaped and its tree torn down
	mu   sync.Mutex
	err  error // set before done closes
	pid  int

	lastActivity atomic.Int64 // unix nanos of last observed output/activity
	timedOut     bool         // guarded by mu
	idleTimedOut bool         // guarded by mu
	stopping     bool         // guarded by mu
}

// Touch records fresh activity on the session, resetting the idle watchdog.
// Drivers that capture stdout through their own pipe (such as ACP over stdio)
// call Touch whenever bytes arrive from the child.
func (s *Session) Touch() {
	s.lastActivity.Store(time.Now().UnixNano())
}

type activityWriter struct {
	w     io.Writer
	touch func()
}

func (a activityWriter) Write(p []byte) (int, error) {
	if len(p) > 0 {
		a.touch()
	}
	return a.w.Write(p)
}

var _ harness.Session = (*Session)(nil)

// Start launches the child. ctx governs the child's whole life: when it ends the
// process tree is killed. Callers that want the child to outlive a request
// context must pass a context that does.
func Start(ctx context.Context, cfg Config) (*Session, error) {
	if cfg.Path == "" {
		return nil, errors.New("proc: empty executable path")
	}
	if cfg.Grace <= 0 {
		cfg.Grace = DefaultGrace
	}
	if cfg.KillWait <= 0 {
		cfg.KillWait = DefaultKillWait
	}
	limit := cfg.OutputLimit
	if limit <= 0 {
		limit = DefaultOutputLimit
	}
	s := &Session{out: newRing(limit), cfg: cfg, done: make(chan struct{})}
	s.Touch()

	wallCtx, wallCancel := ctx, context.CancelFunc(func() {})
	if cfg.Timeout > 0 {
		wallCtx, wallCancel = context.WithTimeout(ctx, cfg.Timeout)
	}
	runCtx, runCancel := wallCtx, wallCancel
	var idleCancel context.CancelFunc
	if cfg.IdleTimeout > 0 {
		runCtx, idleCancel = context.WithCancel(wallCtx)
		runCancel = func() {
			idleCancel()
			wallCancel()
		}
	}
	cmd := exec.CommandContext(runCtx, cfg.Path, cfg.Args...)
	cmd.Dir = cfg.Dir
	cmd.Env = cfg.Env
	aw := activityWriter{w: s.out, touch: s.Touch}
	cmd.Stdout, cmd.Stderr = aw, aw
	if cfg.Stdout != nil {
		cmd.Stdout = cfg.Stdout
	}
	if cfg.Stdin != nil {
		cmd.Stdin = cfg.Stdin
	}
	lifecycle.Isolate(cmd)
	cmd.Cancel = func() error {
		// CommandContext's own kill only reaches the direct child; take the
		// whole tree. The process may already be gone, which is not an error.
		if cmd.Process == nil {
			return nil
		}
		_, _ = lifecycle.KillTree(context.Background(), cmd.Process.Pid, cfg.Grace, cfg.KillWait)
		return nil
	}
	cmd.WaitDelay = cfg.Grace + cfg.KillWait
	s.cmd = cmd
	err := cmd.Start()
	if f, ok := cfg.Stdin.(*os.File); ok {
		_ = f.Close()
	}
	if f, ok := cfg.Stdout.(*os.File); ok {
		_ = f.Close()
	}
	if err != nil {
		runCancel()
		return nil, fmt.Errorf("proc: start %s: %w", cfg.Path, err)
	}
	s.pid = cmd.Process.Pid
	if cfg.IdleTimeout > 0 {
		go func() {
			timer := time.NewTimer(cfg.IdleTimeout)
			defer timer.Stop()
			for {
				select {
				case <-s.done:
					return
				case <-runCtx.Done():
					return
				case <-timer.C:
					elapsed := time.Since(time.Unix(0, s.lastActivity.Load()))
					if elapsed >= cfg.IdleTimeout {
						s.mu.Lock()
						s.idleTimedOut = true
						s.mu.Unlock()
						idleCancel()
						return
					}
					timer.Reset(cfg.IdleTimeout - elapsed)
				}
			}
		}()
	}
	go func() {
		defer runCancel()
		err := cmd.Wait()
		// The leader is gone; anything it left behind in the group must go too.
		// The tree is only walked while the group still has members.
		_, _ = lifecycle.KillTree(context.Background(), s.pid, cfg.Grace, cfg.KillWait)
		s.mu.Lock()
		switch {
		case s.stopping && err != nil:
			err = nil // an ended-by-Stop session is a clean end
		case cfg.Timeout > 0 && errors.Is(wallCtx.Err(), context.DeadlineExceeded) && ctx.Err() == nil:
			s.timedOut = true
			err = ErrTimeout
		case s.idleTimedOut && ctx.Err() == nil:
			s.timedOut = true
			err = ErrIdleTimeout
		}
		s.err = err
		s.pid = 0
		s.mu.Unlock()
		close(s.done)
	}()
	return s, nil
}

// PID implements harness.Session: 0 once the session has ended.
func (s *Session) PID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pid
}

// Wait implements harness.Session.
func (s *Session) Wait(ctx context.Context) error {
	select {
	case <-s.done:
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stop implements harness.Session: SIGTERM to the whole tree, SIGKILL after the
// grace period, and it returns once the process has been reaped. A ctx that
// ends first shortens the grace to nothing, so the tree is still killed.
func (s *Session) Stop(ctx context.Context) error {
	select {
	case <-s.done:
		return nil
	default:
	}
	s.mu.Lock()
	s.stopping = true
	pid := s.pid
	s.mu.Unlock()
	if pid > 0 {
		// A survivor error is not returned here: the reaper below reports the
		// session's real end, and a still-living tree falls through to the
		// detached forced kill when ctx ends first.
		_, _ = lifecycle.KillTree(ctx, pid, s.cfg.Grace, s.cfg.KillWait)
	}
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		// ctx ended before the reaper finished: force once more, detached from ctx.
		if pid > 0 {
			_, _ = lifecycle.KillTree(context.Background(), pid, time.Millisecond, s.cfg.KillWait)
		}
		select {
		case <-s.done:
			return nil
		case <-time.After(s.cfg.KillWait):
			return ctx.Err()
		}
	}
}

// Output implements harness.Session: the newest captured bytes of stdout and
// stderr, interleaved.
func (s *Session) Output() string { return s.out.String() }

// TimedOut reports whether the session's deadline ended it.
func (s *Session) TimedOut() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.timedOut
}

// MergeEnv builds a child environment: base (KEY=value pairs, usually
// os.Environ()) overlaid by each layer in order. Later layers win. The result
// is sorted so it is deterministic.
func MergeEnv(base []string, layers ...map[string]string) []string {
	m := make(map[string]string, len(base))
	for _, kv := range base {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			m[k] = v
		}
	}
	for _, l := range layers {
		for k, v := range l {
			if k != "" && !strings.Contains(k, "=") {
				m[k] = v
			}
		}
	}
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// ControlPlanePrefix marks the variables that carry this system's own control
// plane credentials and addressing (WOLONG_TOKEN, WOLONG_CONNECTOR_TOKEN,
// WOLONG_HOST_TOKEN, WOLONG_API, ...).
const ControlPlanePrefix = "WOLONG_"

// Environ is the environment a launched seat inherits from this process: the
// parent's, minus every WOLONG_* variable. A seat runs an untrusted agent that
// can read its own environment, so daemon and operator credentials must never
// reach it by inheritance; a driver passes one on only explicitly, through its
// BaseEnv or a seat's spec.Env (MergeEnv layers). It is a variable so tests can
// pin the inherited environment.
var Environ = inheritedEnviron

func inheritedEnviron() []string {
	env := os.Environ()
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, ControlPlanePrefix) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// ring keeps the newest limit bytes written to it. It is safe for concurrent use.
type ring struct {
	mu    sync.Mutex
	buf   []byte
	limit int
	drop  bool // bytes were discarded
}

func newRing(limit int) *ring { return &ring{limit: limit} }

func (r *ring) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := len(p)
	if len(p) >= r.limit {
		r.drop = r.drop || len(r.buf) > 0 || len(p) > r.limit
		r.buf = append(r.buf[:0], p[len(p)-r.limit:]...)
		return n, nil
	}
	if over := len(r.buf) + len(p) - r.limit; over > 0 {
		r.buf = append(r.buf[:0], r.buf[over:]...)
		r.drop = true
	}
	r.buf = append(r.buf, p...)
	return n, nil
}

func (r *ring) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.drop {
		return "[earlier output truncated]\n" + string(r.buf)
	}
	return string(r.buf)
}
