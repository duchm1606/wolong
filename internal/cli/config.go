package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/duchoang/wolong/internal/contract"
)

func runConfig(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "error: config requires a subcommand: get or put")
		return 2
	}
	switch args[0] {
	case "get":
		return runConfigGet(args[1:], globals, stdout, stderr)
	case "put":
		return runConfigPut(args[1:], globals, stdout, stderr)
	}
	fmt.Fprintf(stderr, "error: unknown config subcommand %q (want get or put)\n", args[0])
	return 2
}

func parseConfigResource(arg string) (contract.ConfigResource, error) {
	resource := contract.ConfigResource(arg)
	if !resource.Valid() {
		return "", fmt.Errorf("unknown config resource %q (want routing, policy, connections or identity-bindings)", arg)
	}
	return resource, nil
}

type configListResponse struct {
	Version     int                          `json:"version"`
	Resource    contract.ConfigResource      `json:"resource"`
	Connections []contract.ConfigGetResponse `json:"connections"`
}

func indentRawJSON(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return "null"
	}
	pretty, err := json.MarshalIndent(json.RawMessage(trimmed), "", "  ")
	if err != nil {
		return printable(string(trimmed))
	}
	return string(pretty)
}

func renderConfigGet(w io.Writer, res contract.ConfigGetResponse) {
	fmt.Fprintf(w, "resource: %s\n", printable(string(res.Resource)))
	fmt.Fprintf(w, "resourceKey: %s\n", printable(res.ResourceKey))
	fmt.Fprintf(w, "configRev: %d\n", res.ConfigRev)
	fmt.Fprintf(w, "effectiveRev: %d\n", res.EffectiveRev)
	fmt.Fprintln(w, "effective:")
	fmt.Fprintln(w, indentRawJSON(res.Effective))
	fmt.Fprintf(w, "pending: %d\n", len(res.Pending))
	for i, pending := range res.Pending {
		fmt.Fprintf(w, "pending[%d]:\n", i)
		fmt.Fprintf(w, "  configRev: %d\n", pending.ConfigRev)
		fmt.Fprintf(w, "  direction: %s\n", printable(string(pending.Direction)))
		fmt.Fprintf(w, "  proposedBy: %s\n", printable(pending.ProposedBy))
		fmt.Fprintf(w, "  proposedAt: %s\n", renderMillis(pending.ProposedAt))
		fmt.Fprintln(w, "  config:")
		for _, line := range strings.Split(indentRawJSON(pending.Config), "\n") {
			fmt.Fprintf(w, "  %s\n", line)
		}
	}
}

func renderConfigList(w io.Writer, res configListResponse) {
	fmt.Fprintf(w, "resource: %s\n", printable(string(res.Resource)))
	fmt.Fprintf(w, "connections: %d\n", len(res.Connections))
	for i, connection := range res.Connections {
		if i > 0 {
			fmt.Fprintln(w, "---")
		}
		renderConfigGet(w, connection)
	}
}

func runConfigGet(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("config get", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	key := fs.String("key", "", "resource key (for connections, the connectionId)")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "error: config get requires exactly one resource: routing, policy, connections or identity-bindings")
		return 2
	}
	resource, err := parseConfigResource(positional[0])
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	configKey := strings.TrimSpace(*key)
	if resource.Keyed() && configKey == "" {
		res, err := client.listConnectionConfigs(ctx)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		renderConfigList(stdout, res)
		return 0
	}
	res, err := client.fetchConfig(ctx, resource, configKey)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	renderConfigGet(stdout, res)
	return 0
}

func readConfigPayload(filePath, jsonText string) (json.RawMessage, error) {
	var raw []byte
	if filePath != "" {
		b, err := os.ReadFile(filePath)
		if err != nil {
			return nil, fmt.Errorf("read config file: %w", err)
		}
		raw = b
	} else {
		raw = []byte(jsonText)
	}
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) || !json.Valid(raw) {
		return nil, errors.New("config payload must be valid non-null JSON")
	}
	return json.RawMessage(raw), nil
}

func renderConfigPut(w io.Writer, res contract.ConfigPutResponse) {
	fmt.Fprintf(w, "config %s/%s accepted at revision %d\n", printable(string(res.Resource)), printable(res.ResourceKey), res.ConfigRev)
	fmt.Fprintf(w, "direction: %s\n", printable(string(res.Direction)))
	switch res.Status {
	case contract.ApplyEffective:
		fmt.Fprintln(w, "status: effective (in force now)")
	case contract.ApplyNextBoundary:
		fmt.Fprintln(w, "status: accepted_next_boundary (takes effect at the next task/step/session boundary)")
	default:
		fmt.Fprintf(w, "status: %s\n", printable(string(res.Status)))
	}
}

func runConfigPut(args []string, globals globalOptions, stdout, stderr io.Writer) int {
	fs := newFlagSet("config put", stderr)
	apiFlag, tokenFlag := addConnectionFlags(fs, globals)
	key := fs.String("key", "", "resource key (for connections, the connectionId)")
	expectedRev := fs.Int64("expected-rev", -1, "configRev this write expects (0 for initial creation)")
	file := fs.String("file", "", "read the config payload JSON from a file")
	jsonText := fs.String("json", "", "config payload JSON")
	reason := fs.String("reason", "", "audit note stored with the revision")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(positional) != 1 {
		fmt.Fprintln(stderr, "error: config put requires exactly one resource: routing, policy, connections or identity-bindings")
		return 2
	}
	resource, err := parseConfigResource(positional[0])
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if resource.Keyed() && strings.TrimSpace(*key) == "" {
		fmt.Fprintln(stderr, "error: config put connections requires --key <connectionId>")
		return 2
	}
	if *expectedRev < 0 {
		fmt.Fprintln(stderr, "error: config put requires --expected-rev N (0 for initial creation)")
		return 2
	}
	if (*file != "") == (*jsonText != "") {
		fmt.Fprintln(stderr, "error: config put requires exactly one of --file PATH or --json STR")
		return 2
	}
	payload, err := readConfigPayload(*file, *jsonText)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	ctx, cancel := commandContext()
	defer cancel()
	client := newAPIClient(*apiFlag, *tokenFlag)
	res, err := client.putConfig(ctx, resource, strings.TrimSpace(*key), contract.ConfigPutRequest{
		ExpectedConfigRev: *expectedRev,
		Config:            payload,
		Reason:            strings.TrimSpace(*reason),
	})
	if err != nil {
		var statusErr *apiStatusError
		if errors.As(err, &statusErr) && statusErr.status == 409 {
			fmt.Fprintf(stderr, "error: 409 Conflict: %s\n", err)
		} else {
			fmt.Fprintln(stderr, "error:", err)
		}
		return 1
	}
	renderConfigPut(stdout, res)
	return 0
}
