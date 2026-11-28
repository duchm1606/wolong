package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/duchoang/wolong/internal/contract"
)

// runStats serves `wolong stats`, the break-glass read of Core's telemetry.
func runStats(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("stats", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	project := fs.String("project", "", "only this project id")
	since := fs.Int64("since", 0, "window start, Unix milliseconds inclusive (0: beginning)")
	until := fs.Int64("until", 0, "window end, Unix milliseconds exclusive (0: now)")
	jsonOut := fs.Bool("json", false, "print raw StatsResponse JSON")
	positional, err := parseInterspersed(fs, args, "json")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: stats does not accept positional arguments")
		return 2
	}
	if *since < 0 || *until < 0 {
		fmt.Fprintln(stderr, "error: --since and --until must be non-negative Unix millisecond values")
		return 2
	}
	if *since > 0 && *until > 0 && *until <= *since {
		fmt.Fprintln(stderr, "error: --until must be after --since when both are set")
		return 2
	}

	ctx, cancel := commandContext()
	defer cancel()
	stats, raw, err := newAPIClient(*apiFlag, *tokenFlag).fetchStats(ctx, contract.StatsQuery{ProjectID: *project, Since: *since, Until: *until})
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
	renderStats(stdout, stats)
	return 0
}

func renderStats(w io.Writer, stats contract.StatsResponse) {
	fmt.Fprintf(w, "stats generated: %s\n", renderMillis(stats.GeneratedAt))
	project := stats.Query.ProjectID
	if project == "" {
		project = "all"
	}
	fmt.Fprintf(w, "query: project=%s since=%s until=%s\n\n", printable(project), renderStatsBound(stats.Query.Since, "beginning"), renderStatsBound(stats.Query.Until, "now"))

	fmt.Fprintln(w, "USAGE")
	reported := stats.Usage.Records - stats.Usage.UnavailableRecords
	fmt.Fprintf(w, "  seat runs: %d total, %d reported, %d unavailable\n", stats.Usage.Records, reported, stats.Usage.UnavailableRecords)
	fmt.Fprintf(w, "  tokens: input %s, output %s, cache read %s, cache write %s\n", tokenFigure(stats.Usage.InputTokens, reported), tokenFigure(stats.Usage.OutputTokens, reported), tokenFigure(stats.Usage.CacheReadTokens, reported), tokenFigure(stats.Usage.CacheWriteTokens, reported))
	fmt.Fprintf(w, "  cost USD: %s reported (%d/%d reported runs priced; unknown is not free)\n", formatStatsCost(stats.Usage.CostUSD, stats.Usage.CostRecords), stats.Usage.CostRecords, reported)
	fmt.Fprintf(w, "  seat time: %s\n", formatStatsDuration(stats.Usage.DurationMS))
	renderUsageGroupTable(w, "project", "PROJECT", stats.ByProject, func(g contract.UsageGroup) string { return orDash(g.ProjectID) })
	renderUsageGroupTable(w, "host", "HOST", stats.ByHost, func(g contract.UsageGroup) string { return orDash(g.HostID) })
	renderUsageGroupTable(w, "driver/model", "DRIVER/MODEL", stats.ByDriverModel, func(g contract.UsageGroup) string { return orDash(g.DriverID) + "/" + orDash(g.Model) })

	fmt.Fprintln(w, "\nDECISIONS")
	fmt.Fprintf(w, "  opened: %d, closed: %d, open: %d\n", stats.Decisions.Opened, stats.Decisions.Closed, stats.Decisions.Open)
	fmt.Fprintf(w, "  turnaround mean/p50/max: %s (n=%d)\n", formatDurationTriplet(stats.Decisions.Turnaround), stats.Decisions.Turnaround.Count)

	fmt.Fprintln(w, "\nREVIEWS")
	fmt.Fprintf(w, "  reviewed tasks: %d (%d first-pass, %d remediated)\n", stats.Reviews.ReviewedTasks, stats.Reviews.FirstPassTasks, stats.Reviews.RemediatedTasks)
	fmt.Fprintf(w, "  first-pass rate: %.1f%%\n", stats.Reviews.FirstPassRate*100)

	fmt.Fprintln(w, "\nOPERATIONAL HEALTH")
	fmt.Fprintf(w, "  tasks: %d total, %d completed\n", stats.Tasks.Total, stats.Tasks.Completed)
	fmt.Fprintf(w, "  by status: %s\n", formatStatusCounts(stats.Tasks.ByStatus))
	fmt.Fprintf(w, "  completion time mean/p50/max: %s (n=%d)\n", formatDurationTriplet(stats.Tasks.CompletionTime), stats.Tasks.CompletionTime.Count)
	fmt.Fprintf(w, "  stuck loops: %d\n", stats.StuckLoops)
	fmt.Fprintf(w, "  blocked: %d\n", stats.Blocked)
}

func renderStatsBound(ms int64, zero string) string {
	if ms == 0 {
		return zero
	}
	return renderMillis(ms)
}

func renderUsageGroupTable(w io.Writer, title, keyHeading string, groups []contract.UsageGroup, key func(contract.UsageGroup) string) {
	if len(groups) == 0 {
		return
	}
	fmt.Fprintf(w, "  by %s:\n", title)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "    %s\tRUNS\tREPORTED\tUNAVAIL\tINPUT\tOUTPUT\tCACHE R/W\tPRICED\tCOST USD\n", keyHeading)
	for _, g := range groups {
		reported := g.Records - g.UnavailableRecords
		fmt.Fprintf(tw, "    %s\t%d\t%d\t%d\t%s\t%s\t%s/%s\t%d\t%s\n",
			key(g), g.Records, reported, g.UnavailableRecords, tokenFigure(g.InputTokens, reported), tokenFigure(g.OutputTokens, reported),
			tokenFigure(g.CacheReadTokens, reported), tokenFigure(g.CacheWriteTokens, reported), g.CostRecords, formatStatsCost(g.CostUSD, g.CostRecords))
	}
	tw.Flush()
}

// tokenFigure renders a token total. With no reported run at all the total is
// unknown, not zero: it is printed as "-".
func tokenFigure(n int64, reported int) string {
	if reported <= 0 {
		return "-"
	}
	return strconv.FormatInt(n, 10)
}

// formatStatsCost renders a cost total. With no priced run at all the total is
// unknown, which is not free: it is never printed as $0.0000.
func formatStatsCost(cost float64, priced int) string {
	if priced == 0 {
		return "unknown"
	}
	return fmt.Sprintf("$%.4f", cost)
}

func formatStatsDuration(ms int64) string {
	if ms == 0 {
		return "0ms"
	}
	return (time.Duration(ms) * time.Millisecond).String()
}

func formatDurationTriplet(d contract.DurationStats) string {
	return formatStatsDuration(d.MeanMS) + "/" + formatStatsDuration(d.P50MS) + "/" + formatStatsDuration(d.MaxMS)
}

func formatStatusCounts(counts map[string]int) string {
	if len(counts) == 0 {
		return "none"
	}
	statuses := make([]string, 0, len(counts))
	for status := range counts {
		statuses = append(statuses, status)
	}
	sort.Strings(statuses)
	parts := make([]string, 0, len(statuses))
	for _, status := range statuses {
		parts = append(parts, fmt.Sprintf("%s=%d", printable(status), counts[status]))
	}
	return strings.Join(parts, ", ")
}
