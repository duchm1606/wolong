package runner

import (
	"context"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/harness"
)

// Bounds of the curated tail a seat feeds: a seat's raw transcript is never
// forwarded, only a handful of short lines.
const (
	maxActivityLines  = 40
	activityPoll      = 400 * time.Millisecond
	activityLineRunes = 200
)

// streamer turns a live session's captured output into curated seat activity
// lines (one RecordSeatActivity each). It forwards only complete, non-blank
// lines, each clipped, at most maxActivityLines per seat run.
type streamer struct {
	emit    func(kind, line string)
	seen    string
	emitted int
	capped  bool
}

func (s *streamer) feed(out string, final bool) {
	var fresh string
	if strings.HasPrefix(out, s.seen) {
		fresh = out[len(s.seen):]
	} else {
		fresh = out // the bounded capture dropped older bytes: treat what is left as new
	}
	if !final {
		i := strings.LastIndexByte(fresh, '\n')
		if i < 0 {
			return
		}
		fresh = fresh[:i+1]
	}
	if strings.HasPrefix(out, s.seen) {
		s.seen += fresh
	} else {
		s.seen = out
	}
	for _, line := range strings.Split(fresh, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line == "" {
			continue
		}
		if s.emitted >= maxActivityLines {
			if !s.capped {
				s.capped = true
				s.emit("output", "(further seat output is not shown here)")
			}
			return
		}
		if r := []rune(line); len(r) > activityLineRunes {
			line = string(r[:activityLineRunes-1]) + "…"
		}
		s.emitted++
		s.emit("output", line)
	}
}

// follow streams sess's output until the session ends or ctx is cancelled, and
// returns the session's Wait result. On cancellation the session is left
// running: stopping it is the caller's decision.
func follow(ctx context.Context, sess harness.Session, emit func(kind, line string)) error {
	st := &streamer{emit: emit}
	waited := make(chan error, 1)
	go func() { waited <- sess.Wait(context.Background()) }()
	tick := time.NewTicker(activityPoll)
	defer tick.Stop()
	for {
		select {
		case err := <-waited:
			st.feed(sess.Output(), true)
			return err
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			st.feed(sess.Output(), false)
		}
	}
}
