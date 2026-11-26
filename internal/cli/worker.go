package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/duchoang/wolong/internal/connector"
	"github.com/duchoang/wolong/internal/connector/beads"
	"github.com/duchoang/wolong/internal/connector/fake"
)

// Bounds of --claim-ttl: the API sends it as whole milliseconds and accepts at
// most one hour.
const (
	minClaimTTL = time.Millisecond
	maxClaimTTL = time.Hour
)

// stringList is a repeatable, comma-splittable string flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	for _, part := range strings.Split(v, ",") {
		if part = strings.TrimSpace(part); part != "" {
			*l = append(*l, part)
		}
	}
	return nil
}

// runWorker is the connector worker pool as its own OS process. It imports no
// Core or store package: it reaches the daemon only through /v1/outbound/*
// with a connection-bound connector token.
func runWorker(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("worker", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	var connections stringList
	fs.Var(&connections, "connection", "connectionId to serve (repeatable or comma-separated)")
	adapterName := fs.String("adapter", "fake", "platform adapter: \"fake\" (local, isolated) or \"beads\" (bd CLI issue tracker)")
	script := fs.String("fake-script", "delivered", "fake adapter outcomes in order, last repeating: delivered, retryable_error, rate_limited, permanent_error, delivery_uncertain, timeout, hang, panic")
	bdPath := fs.String("bd-path", "bd", "beads adapter: the bd executable (run without a shell)")
	bdDir := fs.String("bd-dir", "", "beads adapter: working directory of the beads database (default: the current directory)")
	bdActor := fs.String("bd-actor", "wolong", "beads adapter: author written on comments; comments by this author are marked isSelfBot")
	bdLabel := fs.String("bd-label", "", "beads adapter: only poll issues carrying this label (comma-separated labels must all match)")
	bdSeed := fs.Bool("bd-seed-baseline", false, "beads adapter: the first poll ever records the existing backlog as a baseline and emits nothing; the baseline is persisted, so a restarted worker resumes from it and still emits work created while it was down")
	bdState := fs.String("bd-state-file", "", "beads adapter: file holding the --bd-seed-baseline cursor (default: <bd-dir>/.wolong-beads-state-<connection>.json); needs --bd-seed-baseline and a single --connection")
	poll := fs.Duration("poll-interval", connector.DefaultPollInterval, "idle wait between claim polls")
	claimTTL := fs.Duration("claim-ttl", connector.DefaultClaimTTL, "how long a claimed delivery stays leased to this worker; Core reports it delivery_uncertain if no receipt arrives in time; must exceed --attempt-timeout")
	attemptTimeout := fs.Duration("attempt-timeout", 0, fmt.Sprintf("bound on one platform call, after which the attempt is delivery_uncertain; must be shorter than --claim-ttl (default: %s, or 90%% of --claim-ttl when that is shorter)", connector.DefaultAttemptTimeout))
	// bd-seed-baseline is a bool flag: without saying so the parser would take the next token as its value.
	positional, err := parseInterspersed(fs, args, "bd-seed-baseline")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 0 {
		fmt.Fprintln(stderr, "error: worker does not accept positional arguments")
		return 2
	}
	if len(connections) == 0 {
		fmt.Fprintln(stderr, "error: worker requires at least one --connection")
		return 2
	}
	if *tokenFlag == "" {
		fmt.Fprintln(stderr, "error: worker requires a connector token (--token or WOLONG_TOKEN)")
		return 2
	}
	if *poll <= 0 {
		fmt.Fprintln(stderr, "error: --poll-interval must be positive")
		return 2
	}
	// The outbound API accepts claimTtlMs up to one hour (and whole milliseconds):
	// refuse here what the daemon would refuse, rather than fail on every claim.
	if *claimTTL < minClaimTTL || *claimTTL > maxClaimTTL {
		fmt.Fprintf(stderr, "error: --claim-ttl must be between %s and %s\n", minClaimTTL, maxClaimTTL)
		return 2
	}
	if *attemptTimeout < 0 {
		fmt.Fprintln(stderr, "error: --attempt-timeout must not be negative")
		return 2
	}
	if *attemptTimeout > 0 && *claimTTL <= *attemptTimeout {
		fmt.Fprintf(stderr, "error: --claim-ttl (%s) must exceed --attempt-timeout (%s): a lease shorter than an attempt expires while the worker is still delivering\n", *claimTTL, *attemptTimeout)
		return 2
	}
	// projectIDs is filled from each connection's config below; adapters are
	// built only after it is complete.
	projectIDs := map[string]string{}
	var newAdapter func(connectionID string) (connector.Adapter, error)
	switch *adapterName {
	case "fake":
		if _, err := fake.FromScript(*script); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		newAdapter = func(string) (connector.Adapter, error) { return fake.FromScript(*script) }
	case "beads":
		if *bdState != "" && !*bdSeed {
			fmt.Fprintln(stderr, "error: --bd-state-file only applies with --bd-seed-baseline")
			return 2
		}
		if *bdState != "" && len(connections) != 1 {
			fmt.Fprintln(stderr, "error: --bd-state-file names one file, so it needs exactly one --connection (omit it to get one state file per connection)")
			return 2
		}
		if *bdDir != "" {
			if info, err := os.Stat(*bdDir); err != nil || !info.IsDir() {
				fmt.Fprintf(stderr, "error: --bd-dir %q is not a directory\n", *bdDir)
				return 2
			}
		}
		newAdapter = func(connectionID string) (connector.Adapter, error) {
			return beads.New(beads.Config{
				BdPath: *bdPath, Dir: *bdDir, ConnectionID: connectionID, ProjectID: projectIDs[connectionID],
				Actor: *bdActor, LabelFilter: *bdLabel, SeedBaseline: *bdSeed, StateFile: *bdState,
			})
		}
	default:
		fmt.Fprintf(stderr, "error: unknown adapter %q (available: \"fake\", \"beads\")\n", *adapterName)
		return 2
	}

	client := connector.NewClient(*apiFlag, *tokenFlag, &http.Client{Timeout: 15 * time.Second})
	// Fail fast when the credential or connection is wrong; a daemon that is
	// merely not up yet is retried by the workers themselves.
	for _, id := range connections {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cfg, err := client.Config(ctx, id)
		cancel()
		if err == nil {
			projectIDs[id] = cfg.ProjectID
		}
		var he *connector.HTTPError
		if errors.As(err, &he) {
			fmt.Fprintf(stderr, "error: connection %s: %v\n", id, err)
			return 1
		}
		if err != nil {
			fmt.Fprintf(stderr, "warning: connection %s: %v (will keep retrying)\n", id, err)
		}
	}
	pool, err := connector.NewPool(connector.PoolConfig{
		Client: client, Connections: connections, PollInterval: *poll, ClaimTTL: *claimTTL, AttemptTimeout: *attemptTimeout,
		NewAdapter: newAdapter,
		Logf:       func(format string, a ...any) { fmt.Fprintf(stderr, format+"\n", a...) },
	})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "wolong worker serving %s via %s adapter against %s\n", strings.Join(connections, ", "), *adapterName, client.Base())
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	pool.Run(signals)
	fmt.Fprintln(stdout, "wolong worker stopped")
	return 0
}
