package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"text/tabwriter"

	"github.com/duchoang/wolong/internal/contract"
)

// runSeats serves `wolong seats`, the break-glass read of the seat roster.
func runSeats(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("seats", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	project := fs.String("project", "", "only this project id")
	host := fs.String("host", "", "only this host id")
	task := fs.String("task", "", "only this task id")
	state := fs.String("state", "", "active, released or all (default all)")
	since := fs.Int64("since", 0, "only seats started at or after this Unix millisecond instant (0: no bound)")
	limit := fs.Int("limit", 0, fmt.Sprintf("seats per page, 1..%d (0: the server default, %d)", contract.SeatsMaxLimit, contract.SeatsDefaultLimit))
	cursor := fs.String("cursor", "", "continue after the nextCursor of the previous page")
	jsonOut := fs.Bool("json", false, "print raw SeatsResponse JSON")
	positional, err := parseInterspersed(fs, args, "json")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: seats does not accept positional arguments")
		return 2
	}
	switch *state {
	case "", contract.SeatsStateAll, contract.SeatsStateActive, contract.SeatsStateReleased:
	default:
		fmt.Fprintln(stderr, "error: --state must be active, released or all")
		return 2
	}
	if *since < 0 {
		fmt.Fprintln(stderr, "error: --since must be a non-negative Unix millisecond value")
		return 2
	}
	if *limit < 0 || *limit > contract.SeatsMaxLimit {
		fmt.Fprintf(stderr, "error: --limit must be between 1 and %d\n", contract.SeatsMaxLimit)
		return 2
	}

	ctx, cancel := commandContext()
	defer cancel()
	seats, raw, err := newAPIClient(*apiFlag, *tokenFlag).fetchSeats(ctx, contract.SeatsQuery{
		ProjectID: *project, HostID: *host, TaskID: *task, State: *state, Since: *since, Limit: *limit, Cursor: *cursor,
	})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if *jsonOut {
		stdout.Write(raw)
		if len(raw) == 0 || raw[len(raw)-1] != '\n' {
			fmt.Fprintln(stdout)
		}
		return 0
	}
	renderSeats(stdout, seats)
	return 0
}

func renderSeats(w io.Writer, resp contract.SeatsResponse) {
	fmt.Fprintf(w, "seats as of: %s\n", renderMillis(resp.AsOf))

	fmt.Fprintln(w, "\nHOSTS")
	if len(resp.Hosts) == 0 {
		fmt.Fprintln(w, "  none")
	} else {
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		fmt.Fprintln(tw, "  HOST\tLABEL\tSTATUS\tUSED\tLIMIT\tIDLE")
		for _, h := range resp.Hosts {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%d\t%d\t%d\n", orDash(h.HostID), orDash(h.Label), orDash(h.Status), h.QuotaUsed, h.QuotaLimit, h.QuotaIdle)
		}
		tw.Flush()
	}

	fmt.Fprintln(w, "\nSEATS")
	if len(resp.Seats) == 0 {
		fmt.Fprintln(w, "  none")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "  SLOT\tTASK\tPROJECT\tHOST\tSEAT\tROLE\tDRIVER/MODEL\tSTATE\tSTARTED\tDURATION\tTOKENS\tCOST USD")
	for _, s := range resp.Seats {
		mode := s.State
		if s.ReadOnly {
			mode += " ro"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\t%s\t%s\n",
			orDash(s.SlotID), orDash(s.TaskID), orDash(s.ProjectID), orDash(s.HostID), orDash(s.SeatID), orDash(s.Role),
			orDash(s.DriverID), orDash(s.Model), orDash(mode), renderMillis(s.StartedAt), formatStatsDuration(s.DurationMS),
			seatTokens(s.Usage), seatCost(s.Usage))
	}
	tw.Flush()
	if resp.NextCursor != "" {
		fmt.Fprintf(w, "\nmore: --cursor %s\n", printable(resp.NextCursor))
	}
}

// seatTokens renders a seat's total tokens. A seat nobody reported on is "-"
// and one whose usage was unavailable is "n/a": neither is ever printed as 0.
func seatTokens(u *contract.SeatUsage) string {
	switch {
	case u == nil:
		return "-"
	case u.TotalTokens == nil:
		return "n/a"
	}
	return strconv.FormatInt(*u.TotalTokens, 10)
}

// seatCost renders a seat's cost. Unknown is "unknown", which is not free; no
// report at all is "-".
func seatCost(u *contract.SeatUsage) string {
	switch {
	case u == nil:
		return "-"
	case u.CostUSD == nil:
		return "unknown"
	}
	return fmt.Sprintf("$%.4f", *u.CostUSD)
}
