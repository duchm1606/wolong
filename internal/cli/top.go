package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	viewpkg "github.com/duchoang/wolong/internal/view"
)

func renderTop(w io.Writer, doc viewpkg.Doc) {
	fmt.Fprintf(w, "snapshotEtag: %s\n", orDash(doc.SnapshotEtag))
	fmt.Fprintf(w, "hosts: %d tasks: %d decisions: %d alerts: %d\n\n", len(doc.Hosts), len(doc.Board.Rows), len(doc.DecisionInbox), len(doc.Alerts))
	renderPS(w, doc)
}

func terminalWriter(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func runTop(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	ctx, stop := streamCommandContext()
	defer stop()
	return runTopContext(ctx, args, globals, stdout, stderr)
}

func runTopContext(ctx context.Context, args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("top", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	once := fs.Bool("once", false, "render one snapshot and exit")
	positional, err := parseInterspersed(fs, args, "once")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: top does not accept positional arguments")
		return 2
	}

	client := newAPIClient(*apiFlag, *tokenFlag)
	doc, _, err := client.fetchView(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return 0
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	liveTTY := !*once && terminalWriter(stdout)
	if liveTTY {
		fmt.Fprint(stdout, "\x1b[H\x1b[2J")
	}
	renderTop(stdout, doc)
	if *once {
		return 0
	}

	lastEventEtag := doc.SnapshotEtag
	err = client.streamViewEventsSince(ctx, doc.SnapshotEtag, func(change viewpkg.ViewChangedEvent) error {
		if change.SnapshotEtag == "" || change.SnapshotEtag == lastEventEtag {
			return nil
		}
		next, _, err := client.fetchView(ctx)
		if err != nil {
			return err
		}
		lastEventEtag = change.SnapshotEtag
		if liveTTY {
			fmt.Fprint(stdout, "\x1b[H\x1b[2J")
		} else {
			fmt.Fprintln(stdout)
		}
		renderTop(stdout, next)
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
