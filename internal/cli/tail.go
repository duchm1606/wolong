package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	viewpkg "github.com/duchoang/wolong/internal/view"
)

func streamCommandContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func parseTailTarget(target, seatFlag string) (taskID, seat string, err error) {
	if target == "" {
		return "", "", errors.New("tail requires <taskId> or <taskId>/<seatId>")
	}
	parts := strings.Split(target, "/")
	if len(parts) > 2 || parts[0] == "" {
		return "", "", fmt.Errorf("invalid tail target %q (want <taskId> or <taskId>/<seatId>)", target)
	}
	taskID = parts[0]
	if len(parts) == 2 {
		if parts[1] == "" {
			return "", "", fmt.Errorf("invalid tail target %q (empty seatId)", target)
		}
		seat = parts[1]
	}
	if seatFlag != "" {
		if seat != "" && seat != seatFlag {
			return "", "", fmt.Errorf("conflicting seat ids %q and --seat %q", seat, seatFlag)
		}
		seat = seatFlag
	}
	return taskID, seat, nil
}

func renderTailLines(w io.Writer, lines []viewpkg.TailLine) {
	for _, line := range lines {
		fmt.Fprintf(w, "%s %s %s\n", renderMillis(line.At), printable(line.Kind), quoteUntrusted(line.Text))
	}
}

func renderTailView(w io.Writer, tail viewpkg.TailView) {
	fmt.Fprintf(w, "taskId: %s\n", printable(tail.TaskID))
	fmt.Fprintf(w, "seatId: %s\n", orDash(tail.SeatID))
	fmt.Fprintf(w, "hostId: %s\n", orDash(tail.HostID))
	fmt.Fprintf(w, "lifecycleTier: %s\n", printable(tail.LifecycleTier))
	fmt.Fprintf(w, "availability: %s\n", printable(string(tail.Availability)))
	if len(tail.Lines) == 0 {
		fmt.Fprintln(w, "lines: (none)")
		return
	}
	fmt.Fprintln(w, "lines:")
	renderTailLines(w, tail.Lines)
}

type tailDeduper struct {
	seenSeq   map[int64]bool
	seenUnseq map[string]bool
	lastSeq   int64
}

func newTailDeduper() *tailDeduper {
	return &tailDeduper{seenSeq: map[int64]bool{}, seenUnseq: map[string]bool{}}
}

func (d *tailDeduper) add(lines []viewpkg.TailLine) []viewpkg.TailLine {
	fresh := make([]viewpkg.TailLine, 0, len(lines))
	for _, line := range lines {
		if line.Seq != 0 {
			if line.Seq <= d.lastSeq || d.seenSeq[line.Seq] {
				continue
			}
			d.seenSeq[line.Seq] = true
			if line.Seq > d.lastSeq {
				d.lastSeq = line.Seq
			}
		} else {
			key := fmt.Sprintf("%d\x00%s\x00%s", line.At, line.Kind, line.Text)
			if d.seenUnseq[key] {
				continue
			}
			d.seenUnseq[key] = true
		}
		fresh = append(fresh, line)
	}
	return fresh
}

func writeRawJSONLine(w io.Writer, raw []byte) {
	w.Write(raw)
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		fmt.Fprintln(w)
	}
}

func runTail(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	ctx, stop := streamCommandContext()
	defer stop()
	return runTailContext(ctx, args, globals, stdout, stderr)
}

func runTailContext(ctx context.Context, args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("tail", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	seatFlag := fs.String("seat", "", "seatId when the target is only a taskId")
	jsonOut := fs.Bool("json", false, "print TailView JSON")
	follow := false
	fs.BoolVar(&follow, "f", false, "follow new curated activity")
	fs.BoolVar(&follow, "follow", false, "follow new curated activity")
	positional, err := parseInterspersed(fs, args, "json", "f", "follow")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "error: tail requires exactly one <taskId> or <taskId>/<seatId>")
		return 2
	}
	taskID, seat, err := parseTailTarget(positional[0], strings.TrimSpace(*seatFlag))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}

	client := newAPIClient(*apiFlag, *tokenFlag)
	tail, raw, err := client.fetchTail(ctx, taskID, seat, 0)
	if err != nil {
		if ctx.Err() != nil {
			return 0
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	dedupe := newTailDeduper()
	initialLines := tail.Lines
	if follow {
		initialLines = dedupe.add(tail.Lines)
		tail.Lines = initialLines
	}
	if *jsonOut {
		writeRawJSONLine(stdout, raw)
	} else {
		renderTailView(stdout, tail)
	}
	if !follow {
		return 0
	}

	err = client.streamViewEvents(ctx, func(viewpkg.ViewChangedEvent) error {
		updated, _, err := client.fetchTail(ctx, taskID, seat, dedupe.lastSeq)
		if err != nil {
			return err
		}
		fresh := dedupe.add(updated.Lines)
		if len(fresh) == 0 {
			return nil
		}
		if *jsonOut {
			updated.Lines = fresh
			raw, err := json.Marshal(updated)
			if err != nil {
				return err
			}
			writeRawJSONLine(stdout, raw)
		} else {
			renderTailLines(stdout, fresh)
		}
		return nil
	})
	if ctx.Err() != nil {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}
