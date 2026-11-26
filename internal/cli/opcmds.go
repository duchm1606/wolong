package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

// Break-glass and lifecycle commands. They authenticate with an Operator API
// token and are human-only: Core refuses a service principal, so a "service"
// token gets a recorded 403 here, never a silent no-op.

type taskCommandResult struct {
	TaskID        string  `json:"taskId"`
	Command       string  `json:"command"`
	Status        string  `json:"status"`
	LifecycleTier string  `json:"lifecycleTier"`
	StopState     *string `json:"stopState"`
	LeaseEpoch    int     `json:"leaseEpoch"`
	HomeHostID    string  `json:"homeHostId"`
}

// runTaskCommand serves `wolong stop|pause|resume|archive|unarchive|reopen <taskId>`.
func runTaskCommand(cmd contract.TaskCommand, args []string, globals globalOptions, stdout, stderr io.Writer) int {
	name := string(cmd)
	fs := newFlagSet(name, stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 || positional[0] == "" {
		fmt.Fprintf(stderr, "error: %s requires exactly one <taskId>\n", name)
		return 2
	}
	taskID := positional[0]
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	var res taskCommandResult
	if err := client.postJSON(ctx, "/v1/tasks/"+url.PathEscape(taskID)+"/commands", map[string]any{"command": name}, &res); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	renderTaskCommand(stdout, cmd, res)
	return 0
}

func renderTaskCommand(w io.Writer, cmd contract.TaskCommand, res taskCommandResult) {
	fmt.Fprintf(w, "task %s: %s applied\n", printable(res.TaskID), cmd)
	fmt.Fprintf(w, "status: %s (%s)\n", printable(res.Status), printable(res.LifecycleTier))
	fmt.Fprintf(w, "stop state: %s\n", renderStopState(res.StopState))
	fmt.Fprintf(w, "lease epoch: %d\n", res.LeaseEpoch)
	fmt.Fprintf(w, "home host: %s\n", orDash(res.HomeHostID))
	if res.StopState != nil && *res.StopState == string(contract.StopRequested) {
		fmt.Fprintln(w, "note: stop_requested is a request. Nothing is confirmed stopped until the owning host confirms it at this lease epoch.")
	}
}

type hostCommandResult struct {
	HostID  string `json:"hostId"`
	Command string `json:"command"`
	Applied bool   `json:"applied"`
}

// runHostCommand serves `wolong drain|undrain <hostId>` and, with a reason,
// `wolong host declare-dead <hostId> --reason "..."`.
func runHostCommand(cmd contract.HostCommand, name string, args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet(name, stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	reason := new(string)
	if cmd == contract.HostCmdDeclareDead {
		reason = fs.String("reason", "", "why the host is declared dead (required, recorded in the ledger)")
	}
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 || positional[0] == "" {
		fmt.Fprintf(stderr, "error: %s requires exactly one <hostId>\n", name)
		return 2
	}
	if cmd == contract.HostCmdDeclareDead && strings.TrimSpace(*reason) == "" {
		fmt.Fprintf(stderr, "error: %s requires --reason \"...\"\n", name)
		return 2
	}
	hostID := positional[0]
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	var res hostCommandResult
	body := map[string]any{"command": string(cmd)}
	if cmd == contract.HostCmdDeclareDead {
		body["reason"] = strings.TrimSpace(*reason)
	}
	if err := client.postJSON(ctx, "/v1/hosts/"+url.PathEscape(hostID)+"/commands", body, &res); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	switch cmd {
	case contract.HostCmdDrain:
		fmt.Fprintf(stdout, "host %s: draining (no new placement; running work continues)\n", printable(res.HostID))
	case contract.HostCmdUndrain:
		fmt.Fprintf(stdout, "host %s: undrained\n", printable(res.HostID))
	case contract.HostCmdDeclareDead:
		fmt.Fprintf(stdout, "host %s: declared dead\n", printable(res.HostID))
		fmt.Fprintf(stdout, "reason: %s\n", untrusted(strings.TrimSpace(*reason)))
		// The command's effect on tasks is read back from the ledger view, not assumed.
		doc, _, err := client.fetchView(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "warning: declared dead, but the task states could not be read back:", err)
			return 0
		}
		revoked := 0
		for _, r := range doc.Board.Rows {
			if r.HomeHostID != hostID || r.StopState == nil {
				continue
			}
			revoked++
			fmt.Fprintf(stdout, "task %s: %s (lease epoch %d)\n", r.TaskID, renderStopState(r.StopState), r.LeaseEpoch)
		}
		if revoked == 0 {
			fmt.Fprintln(stdout, "no write-authority task leases were homed on this host")
		} else {
			fmt.Fprintln(stdout, "note: lease_revoked_unconfirmed revokes authority in the ledger only. The remote process is NOT confirmed stopped.")
		}
	}
	return 0
}

// runHostRegister serves `wolong host register <hostId> [--label TEXT] [--quota N] [--open-tasks N]`:
// an operator's registration of a host that runs on another machine. The host
// starts with no capabilities and is not placeable until its own runner's first
// heartbeat (wolong host-runner) advertises them.
func runHostRegister(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("host register", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	label := fs.String("label", "", "a name for people (default: the host id)")
	quota := fs.Int("quota", 4, "hard limit of seats the host runs at once")
	openTasks := fs.Int("open-tasks", 8, "limit of open tasks homed on the host")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 || positional[0] == "" {
		fmt.Fprintln(stderr, "error: host register requires exactly one <hostId>")
		return 2
	}
	hostID := positional[0]
	if strings.TrimSpace(*label) == "" {
		*label = hostID
	}
	ctx, cancel := commandContext()
	defer cancel()
	var res contract.RegisterHostResponse
	err = newAPIClient(*apiFlag, *tokenFlag).postJSON(ctx, "/v1/hosts", contract.RegisterHostRequest{HostID: hostID, Label: *label, QuotaLimit: *quota, OpenTasksLimit: *openTasks}, &res)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "host %s: registered (%s; quota %d, open tasks %d)\n", printable(res.HostID), res.Status, res.QuotaLimit, res.OpenTasksLimit)
	fmt.Fprintln(stdout, "it is placeable once its runner's first heartbeat arrives: wolong host-runner --host-id", printable(res.HostID))
	return 0
}

// runHostGroup serves `wolong host <subcommand>`.
func runHostGroup(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: host requires a subcommand: register, declare-dead")
		return 2
	}
	switch args[0] {
	case "register":
		return runHostRegister(args[1:], globals, stdout, stderr)
	case "declare-dead":
		return runHostCommand(contract.HostCmdDeclareDead, "host declare-dead", args[1:], globals, stdout, stderr)
	}
	fmt.Fprintf(stderr, "error: unknown host subcommand %q (want register or declare-dead)\n", args[0])
	return 2
}
