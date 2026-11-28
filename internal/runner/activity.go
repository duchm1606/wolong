package runner

import (
	"context"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/harness"
	"github.com/duchoang/wolong/internal/redact"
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
	// sent are the lines already forwarded, so output that changes shape (a
	// session whose Output is its newest message rather than a growing capture,
	// or a capture that dropped older bytes) never forwards one line twice.
	sent map[string]bool
}

func (s *streamer) feed(out string, final bool) {
	var fresh string
	reshaped := !strings.HasPrefix(out, s.seen)
	if !reshaped {
		fresh = out[len(s.seen):]
	} else {
		fresh = out // the output changed shape: what is left is new, unless it was already sent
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
		// A growing capture may repeat a line on purpose; only output that changed
		// shape (and so replays lines already forwarded) is filtered.
		if line == "" || reshaped && s.sent[line] {
			continue
		}
		if s.sent == nil {
			s.sent = map[string]bool{}
		}
		s.sent[line] = true
		if s.emitted >= maxActivityLines {
			if !s.capped {
				s.capped = true
				s.emit("output", "(further seat output is not shown here)")
			}
			return
		}
		line = redact.Secrets(line) // before it is clipped, so a credential cut in half is still masked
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
