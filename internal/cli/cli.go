// Package cli implements the single-binary wolong operator CLI.
package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

const defaultAPIURL = "http://127.0.0.1:7420"

var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

// Main is the cmd/wolong entry point.
func Main() { os.Exit(Run(os.Args[1:], os.Stdout, os.Stderr)) }

type globalOptions struct {
	api   string
	token string
}

// Run executes one CLI invocation and returns its process exit code.
func Run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		usage(stdout)
		return 0
	}
	if len(args) == 1 && (args[0] == "version" || args[0] == "--version" || args[0] == "-version" || args[0] == "-v") {
		fmt.Fprintf(stdout, "wolong %s (commit %s, built %s)\n", Version, Commit, BuildDate)
		return 0
	}
	rest, globals, err := splitGlobalFlags(args)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		usage(stderr)
		return 2
	}
	if len(rest) == 0 {
		usage(stderr)
		return 2
	}
	cmd, args := rest[0], rest[1:]
	switch cmd {
	case "serve":
		return runServe(args, stdout, stderr)
	case "host-runner", "runner":
		return runHostRunner(args, globals, stdout, stderr)
	case "worker":
		return runWorker(args, globals, stdout, stderr)
	case "ps":
		return runPS(args, globals, stdout, stderr)
	case "stats":
		return runStats(args, globals, stdout, stderr)
	case "seats":
		return runSeats(args, globals, stdout, stderr)
	case "top":
		return runTop(args, globals, stdout, stderr)
	case "tail":
		return runTail(args, globals, stdout, stderr)
	case "config":
		return runConfig(args, globals, stdout, stderr)
	case "why":
		return runWhy(args, globals, stdout, stderr)
	case "decide":
		return runDecide(args, globals, stdout, stderr)
	case "doctor":
		return runDoctor(args, globals, stdout, stderr)
	case "ingest-signal":
		return runIngestSignal(args, globals, stdout, stderr)
	case "stop", "pause", "resume", "archive", "unarchive", "reopen":
		return runTaskCommand(contract.TaskCommand(cmd), args, globals, stdout, stderr)
	case "drain":
		return runHostCommand(contract.HostCmdDrain, "drain", args, globals, stdout, stderr)
	case "undrain":
		return runHostCommand(contract.HostCmdUndrain, "undrain", args, globals, stdout, stderr)
	case "host":
		return runHostGroup(args, globals, stdout, stderr)
	case "help":
		usage(stdout)
		return 0
	default:
		fmt.Fprintf(stderr, "error: unknown command %q\n", cmd)
		usage(stderr)
		return 2
	}
}

func usage(w io.Writer) {
	fmt.Fprint(w, `wolong - local isolated Wolong operator CLI

Usage:
  wolong [--api URL] [--token TOKEN] <command> [arguments]

Commands:
  serve --db PATH [--listen ADDR] [--bootstrap-local] [--expiry-interval D] [--decision-ttl D]
        [--outbound-sweep-interval D] [--heartbeat-interval D] [--heartbeat-timeout D] [--partition-ttl D]
        [--archive-grace D] [--host-sweep-interval D] [--lifecycle-sweep-interval D] [--workspace-root DIR]
        [--claude-bin PATH] [--codex-bin PATH] [--devin-bin PATH]
        [--repo DIR --verify-cmd CMD [--base-branch REF] [--runner-interval D]]
        [--projects-file PATH] [--full-access-builders]
        [--host-token HOSTID=TOKEN ...] [--host-tokens-file PATH]
                                         --repo turns on the seat launcher: read-only scouts, builders in per-task git
                                         worktrees under --workspace-root, independent verifiers/reviewers per the
                                         blast-radius rules, and acceptance only on a runner-verified commit
                                         --base-branch is the ref of --repo that worktrees fork from (default: its HEAD)
                                         --projects-file serves several projects from one runner: a JSON object
                                         {"<projectId>": {"repoPath": DIR, "baseBranch": REF, "verifyCmd": CMD, "artifactExcludes": [GLOB...]}};
                                         --repo/--verify-cmd stay the default of every project not listed, and it may
                                         be used without --repo (each project then needs a verifyCmd or --verify-cmd)
                                         --full-access-builders runs builder seats with NO sandbox, with the full
                                         permissions of the host user, in the task's worktree (claude-code
                                         bypassPermissions, codex danger-full-access, devin auto-approve); scouts,
                                         verifiers and reviewers stay read-only
                                         --host-token / --host-tokens-file give each REMOTE host its own credential
                                         (one token per host, never shared): a host holding it reaches only
                                         /v1/hosts/<its id>/..., and an operator registers the host first with
                                         "wolong host register". host_local keeps its credential in the token file
  host-runner [--api URL] --host-id ID [--host-token TOKEN] --workspace-root DIR
        (--repo DIR --verify-cmd CMD [--base-branch REF] | --projects-file PATH)
        [--runner-interval D] [--heartbeat-interval D] [--full-access-builders]
        [--claude-bin PATH] [--codex-bin PATH] [--devin-bin PATH] [--harness-timeout D] [--harness-idle-timeout D] [--seat-warn-after D] ...
                                         the runner of ONE host in a separate process (alias: runner): it heartbeats
                                         to Core (advertising the harnesses it can enforce and the write leases it
                                         holds), runs the tasks homed on it, and runs the independent read-only
                                         seats (scouts, verifiers, reviewers) Core places on it, each against a
                                         detached checkout of the exact commit it is pinned to. It talks to Core
                                         over HTTP with the host credential only (--host-token or WOLONG_HOST_TOKEN,
                                         never WOLONG_TOKEN); the repository must contain the commits to review
  worker --connection ID [--connection ID ...] [--adapter fake] [--fake-script LIST] [--poll-interval D] [--claim-ttl D] [--attempt-timeout D]
  ps [--json|--view]
  stats [--project ID] [--since UNIX_MS] [--until UNIX_MS] [--json]
                                         pilot usage, decision, review and operational telemetry
  seats [--project ID] [--host ID] [--task ID] [--state active|released|all] [--since UNIX_MS] [--limit N] [--cursor C] [--json]
                                         seat roster, newest first, with per-seat usage and per-host capacity
  top [--once]                           live ViewDoc dashboard driven by view_changed SSE
  tail <taskId|taskId/seatId> [--seat ID] [-f|--follow] [--json]
  config get <routing|policy|connections|identity-bindings> [--key ID]
  config put <routing|policy|connections|identity-bindings> [--key ID]
        --expected-rev N (--file PATH | --json JSON) [--reason TEXT]
  why <taskId|decisionId>
  decide <decisionId> --choice <choiceId> [--rev N]
  doctor
  ingest-signal [--sample | --file PATH |
        --ref ID [--title TEXT] [--body TEXT] [--project ID] [--kind KIND]
        [--connection ID] [--actor ID] [--source-event-id ID]]
  stop <taskId>                          request a stop (stop_requested; the owning host must confirm)
  pause|resume|archive|unarchive|reopen <taskId>
  drain <hostId> | undrain <hostId>      stop / resume new placement on a host
  host register <hostId> [--label TEXT] [--quota N] [--open-tasks N]
                                         register a host that runs on another machine (it is placeable once its
                                         runner's first heartbeat arrives)
  host declare-dead <hostId> --reason "..."
                                         revoke the leases of an unreachable host (lease_revoked_unconfirmed)
  version                                print binary version and build metadata

ingest-signal and worker authenticate with a connector token (the "connector"
entry of wolong-local-tokens.json); every other command uses an Operator API
token ("human" or "service"). The two are not interchangeable. stop, drain, undrain,
host declare-dead and the other task commands are human-only: a "service" token
is refused. The "host" entry of the token file (and every --host-token) is for a host
runner talking to the host API and is accepted by no other CLI command. worker is the
connector worker pool: a separate process that talks to "wolong serve" over
HTTP only.

Connection flags may also follow the command. Defaults come from WOLONG_API
(default http://127.0.0.1:7420) and WOLONG_TOKEN.
`)
}

func splitGlobalFlags(args []string) ([]string, globalOptions, error) {
	var g globalOptions
	for len(args) > 0 {
		a := args[0]
		if a == "--" {
			return args[1:], g, nil
		}
		if len(a) < 2 || a[0] != '-' {
			return args, g, nil
		}
		nameval := strings.TrimLeft(a, "-")
		name, value, hasValue := strings.Cut(nameval, "=")
		if name != "api" && name != "token" {
			return nil, g, fmt.Errorf("unknown global flag --%s", name)
		}
		args = args[1:]
		if !hasValue {
			if len(args) == 0 {
				return nil, g, fmt.Errorf("global flag --%s requires a value", name)
			}
			value, args = args[0], args[1:]
		}
		if name == "api" {
			g.api = value
		} else {
			g.token = value
		}
	}
	return args, g, nil
}

func connectionDefaults(g globalOptions) (api, token string) {
	api = firstNonEmpty(g.api, os.Getenv("WOLONG_API"), defaultAPIURL)
	token = firstNonEmpty(g.token, os.Getenv("WOLONG_TOKEN"))
	return api, token
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseInterspersed lets commands use the documented form
// `wolong decide <id> --choice <choice>` even though flag.Parse normally
// stops at the first positional argument.
func parseInterspersed(fs *flag.FlagSet, args []string, boolFlags ...string) ([]string, error) {
	bools := map[string]bool{"h": true, "help": true}
	for _, name := range boolFlags {
		bools[name] = true
	}
	flagArgs := make([]string, 0, len(args))
	positional := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			positional = append(positional, a)
			continue
		}
		nameval := strings.TrimLeft(a, "-")
		name, _, hasValue := strings.Cut(nameval, "=")
		flagArgs = append(flagArgs, a)
		if !hasValue && !bools[name] {
			if i+1 >= len(args) {
				return nil, fmt.Errorf("flag --%s requires a value", name)
			}
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}
	if err := fs.Parse(append(flagArgs, positional...)); err != nil {
		return nil, err
	}
	return positional, nil
}
