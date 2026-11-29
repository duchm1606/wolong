package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/runner"
)

const (
	hostTokenEnv = "WOLONG_HOST_TOKEN"

	defaultHostHeartbeatInterval = 5 * time.Second
	firstBeatTimeout             = 15 * time.Second
)

// runHostRunner serves `wolong host-runner` (alias `wolong runner`): the runner of
// ONE host as a process of its own, possibly on another machine than Core.
//
// It authenticates with a host credential (--host-token or WOLONG_HOST_TOKEN)
// bound to --host-id and nothing else: the Operator token (WOLONG_TOKEN) and the
// connector token are other surfaces and are neither read nor accepted here. Two
// loops run until the process is signalled:
//
//   - the heartbeat, which advertises the harnesses this host can enforce and the
//     write leases it holds, and carries out every stop Core asks for;
//   - the runner itself, which runs the tasks homed on this host and the
//     read-only seats Core placed on it, both over HTTP.
func runHostRunner(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("host-runner", stderr)
	defaultAPI, _ := connectionDefaults(globalOptions{api: globals.api})
	apiURL := fs.String("api", defaultAPI, "base URL of Core's API (default $WOLONG_API, else "+defaultAPIURL+")")
	hostID := fs.String("host-id", "", "the host this runner provides compute for (registered by an operator with `wolong host register`)")
	hostToken := fs.String("host-token", "", "the credential bound to --host-id (default: the value of $"+hostTokenEnv+", read after parsing so it is never echoed; never $WOLONG_TOKEN)")
	heartbeat := fs.Duration("heartbeat-interval", defaultHostHeartbeatInterval, "how often the host heartbeats to Core (it must be shorter than Core's --heartbeat-timeout)")
	workspaceRoot := fs.String("workspace-root", "", "directory the task worktrees and the read-only seats' snapshots are created under (required)")
	var ho harnessOptions
	devinArgs := addHarnessFlags(fs, &ho)
	var ro runnerOptions
	addRunnerFlags(fs, &ro)
	positional, err := parseInterspersed(fs, args, "devin-auto-approve", "full-access-builders")
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *hostToken == "" {
		*hostToken = os.Getenv(hostTokenEnv)
	}
	switch {
	case len(positional) != 0:
		fmt.Fprintln(stderr, "error: host-runner does not accept positional arguments")
		return 2
	case globals.token != "":
		fmt.Fprintf(stderr, "error: host-runner authenticates with a host credential (--host-token or %s), not --token: the Operator token never goes to a host runner\n", hostTokenEnv)
		return 2
	case strings.TrimSpace(*hostID) == "":
		fmt.Fprintln(stderr, "error: host-runner requires --host-id")
		return 2
	case strings.TrimSpace(*hostToken) == "":
		fmt.Fprintf(stderr, "error: host-runner requires a host credential (--host-token or %s)\n", hostTokenEnv)
		return 2
	case *heartbeat <= 0:
		fmt.Fprintln(stderr, "error: --heartbeat-interval must be positive")
		return 2
	case strings.TrimSpace(*workspaceRoot) == "":
		fmt.Fprintln(stderr, "error: host-runner requires --workspace-root")
		return 2
	}
	ho.devinArgs = strings.Fields(*devinArgs)
	if err := ho.validate(); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if err := ro.validate(fs); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if !ro.enabled() {
		fmt.Fprintln(stderr, "error: host-runner needs --repo (with --verify-cmd) or --projects-file: it has no work to run without a repository")
		return 2
	}
	root, err := filepath.Abs(*workspaceRoot)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	client, err := runner.NewHTTPClient(*apiURL, *hostID, *hostToken)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if plainHTTPBeyondLoopback(*apiURL) {
		fmt.Fprintf(stderr, "warning: %s is plain http to a host that is not this machine: the host credential crosses the network in the clear; use https or a tunnel\n", *apiURL)
	}
	ho.liveOnly = true // a runner that fell back to a no-op stub would "run" seats that do nothing
	ho.fullAccessBuilders = ro.fullAccessBuilders
	reg, live, err := buildHarnessRegistry(ho)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if len(live) == 0 {
		fmt.Fprintln(stderr, "error: host-runner needs at least one live harness driver (--claude-bin, --codex-bin or --devin-bin): a stub driver runs no process")
		return 2
	}
	pctx, pcancel := context.WithTimeout(context.Background(), 20*time.Second)
	err = runner.PreflightPS(pctx)
	if err == nil && ro.repo != "" {
		err = runner.PreflightBase(pctx, ro.repo, ro.baseBranch, root)
	}
	if err == nil {
		err = runner.PreflightProjects(pctx, ro.projects, root)
	}
	pcancel()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	run, err := runner.New(runner.Config{
		Core: client, Registry: reg, HostID: *hostID, Repo: ro.repo, BaseBranch: ro.baseBranch, Projects: ro.projects,
		DeliveryMode: ro.deliveryMode, DeliveryHook: ro.deliveryHook,
		UnrestrictedBuilders: ro.fullAccessBuilders, WorkspaceRoot: root, VerifyCmd: ro.verifyCmd, Interval: ro.interval, Log: stderr,
		SeatTimeout:     ho.timeout,
		SeatIdleTimeout: runnerDurationOpt(ho.idleTimeout),
		SeatWarnAfter:   runnerDurationOpt(ho.warnAfter),
	})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}

	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The first heartbeat is what makes a registered host placeable. A credential
	// Core refuses is final: say so now instead of retrying it forever.
	bctx, bcancel := context.WithTimeout(signals, firstBeatTimeout)
	err = run.Beat(bctx)
	bcancel()
	if ce := credentialRefusal(err); ce != nil {
		fmt.Fprintf(stderr, "error: Core refused the host credential of %s: %v\n", *hostID, ce)
		run.Close()
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "warning: first heartbeat to %s failed (%v): retrying every %s\n", *apiURL, err, *heartbeat)
	}

	fmt.Fprintf(stdout, "wolong host-runner: host %s -> %s (live harness drivers: %s)\n", *hostID, *apiURL, strings.Join(live, ", "))
	if ro.repo != "" {
		base := ""
		if ro.baseBranch != "" {
			base = ", base " + ro.baseBranch
		}
		fmt.Fprintf(stdout, "runner: on (repo %s%s, workspaces %s, verify %q)\n", ro.repo, base, root, ro.verifyCmd)
	} else {
		fmt.Fprintf(stdout, "runner: on (workspaces %s)\n", root)
	}
	if len(ro.projects) > 0 {
		ids := make([]string, 0, len(ro.projects))
		for id := range ro.projects {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		fmt.Fprintf(stdout, "runner: projects %s (from %s)\n", strings.Join(ids, ", "), ro.projectsFile)
	}
	if ro.fullAccessBuilders {
		fmt.Fprintln(stdout, "runner: FULL ACCESS builders: builder seats run without a sandbox, with the permissions of this user")
	}

	var loops sync.WaitGroup
	loops.Add(2)
	go func() {
		defer loops.Done()
		runSweeps(signals, "heartbeat", *heartbeat, stderr, run.Beat)
	}()
	go func() {
		defer loops.Done()
		run.Run(signals) // returns once its context ends and every seat it started is stopped
	}()
	<-signals.Done()
	fmt.Fprintln(stdout, "wolong host-runner shutting down")
	loops.Wait()
	return 0
}

// plainHTTPBeyondLoopback reports whether the URL is http (not https) to a host
// that is not the loopback of this machine.
func plainHTTPBeyondLoopback(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return false
	}
	ip := net.ParseIP(host)
	return ip == nil || !ip.IsLoopback()
}

// credentialRefusal is the structured refusal of a credential Core will never
// accept as it is: an unknown token, one bound to another host, or one of
// another class. nil for anything a retry can fix.
func credentialRefusal(err error) *contract.CoreError {
	var ce *contract.CoreError
	if !errors.As(err, &ce) {
		return nil
	}
	switch {
	case ce.Kind == contract.ErrUnauthenticated:
		return ce
	case ce.Kind == contract.ErrDenied && (ce.Code == "host_not_bound" || ce.Code == "wrong_credential_type"):
		return ce
	}
	return nil
}
