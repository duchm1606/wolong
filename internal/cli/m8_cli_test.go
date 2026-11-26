package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
)

const (
	tokX = "token-of-host-x-0123456789abcdef"
	tokY = "token-of-host-y-0123456789abcdef"
)

func TestHostTokenFlag(t *testing.T) {
	var f hostTokenFlag
	for _, v := range []string{"host_x=" + tokX, "host_y=" + tokY} {
		if err := f.Set(v); err != nil {
			t.Fatalf("%s: %v", v, err)
		}
	}
	if f["host_x"] != tokX || f["host_y"] != tokY || len(f) != 2 {
		t.Fatalf("flag = %v", f)
	}
	if got := f.String(); got != "host_x,host_y" || strings.Contains(got, "token") {
		t.Fatalf("String() = %q: it must list host ids and never a token", got)
	}
	for name, v := range map[string]string{
		"no equals":       "host_z",
		"no token":        "host_z=",
		"no host":         "=" + tokX,
		"a host twice":    "host_x=" + tokY + "-other",
		"a token twice":   "host_z=" + tokX,
		"just whitespace": " = ",
	} {
		if err := f.Set(v); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(f) != 2 {
		t.Fatalf("a refused flag changed the set: %v", f)
	}
	for name, bad := range map[string]hostTokenFlag{
		"the daemon's own host": {localHostID: tokX},
		"a path as a host id":   {"a/b": tokX},
		"a short token":         {"host_x": "short"},
	} {
		if err := bad.validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHostTokensFile(t *testing.T) {
	write := func(mode os.FileMode, body string) string {
		p := filepath.Join(t.TempDir(), "hosts.json")
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	got, err := loadHostTokensFile(write(0o600, `{"host_x":"`+tokX+`","host_y":"`+tokY+`"}`))
	if err != nil || got["host_x"] != tokX || got["host_y"] != tokY {
		t.Fatalf("%v %v", got, err)
	}
	for name, body := range map[string]string{
		"not an object":    `["host_x"]`,
		"empty":            `{}`,
		"a non-string":     `{"host_x": 5}`,
		"a blank token":    `{"host_x": " "}`,
		"a host twice":     `{"host_x":"` + tokX + `","host_x":"` + tokY + `"}`,
		"a shared token":   `{"host_x":"` + tokX + `","host_y":"` + tokX + `"}`,
		"a second object":  `{"host_x":"` + tokX + `"} {"host_y":"` + tokY + `"}`,
		"trailing garbage": `{"host_x":"` + tokX + `"} x`,
	} {
		if _, err := loadHostTokensFile(write(0o600, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// it holds credentials: a file others can read is refused
	if _, err := loadHostTokensFile(write(0o644, `{"host_x":"`+tokX+`"}`)); err == nil || !strings.Contains(err.Error(), "readable by group or others") {
		t.Errorf("a world-readable credentials file: %v", err)
	}
	if _, err := loadHostTokensFile(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("a missing file was accepted")
	}
	// flags and file merge; a host may come from one of them only
	merged, err := mergeHostTokens(hostTokenFlag{"host_x": tokX}, hostTokenFlag{"host_y": tokY})
	if err != nil || len(merged) != 2 {
		t.Fatalf("merge: %v %v", merged, err)
	}
	if _, err := mergeHostTokens(hostTokenFlag{"host_x": tokX}, hostTokenFlag{"host_x": tokY}); err == nil {
		t.Error("a host given by flag and by file was accepted")
	}
	if _, err := mergeHostTokens(hostTokenFlag{"host_x": tokX}, hostTokenFlag{"host_y": tokX}); err == nil {
		t.Error("one token for two hosts (one by flag, one by file) was accepted")
	}
}

func TestServeHostTokenFlagsFailFast(t *testing.T) {
	good := filepath.Join(t.TempDir(), "hosts.json")
	if err := os.WriteFile(good, []byte(`{"host_y":"`+tokY+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		msg  string
	}{
		{"no host id", []string{"--host-token", tokX}, "expected <hostId>=<token>"},
		{"the daemon's own host", []string{"--host-token", "host_local=" + tokX}, "the daemon's own host"},
		{"a short token", []string{"--host-token", "host_x=abc"}, "shorter than 16"},
		{"a missing file", []string{"--host-tokens-file", filepath.Join(t.TempDir(), "x.json")}, "--host-tokens-file"},
		{"a host in the flag and the file", []string{"--host-token", "host_y=" + tokX, "--host-tokens-file", good}, "given a credential twice"},
	} {
		code, stderr := serveExit(t, tc.args...)
		if code != 2 || !strings.Contains(stderr, tc.msg) {
			t.Errorf("%s: exit %d, stderr %q; want exit 2 containing %q", tc.name, code, stderr, tc.msg)
		}
	}
}

// The daemon accepts a remote host's credential on that host's path only, and
// the single-host credential of the token file keeps working untouched.
func TestPrepareDaemonAcceptsRemoteHostCredentials(t *testing.T) {
	opts := daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t), hostTokens: hostTokenFlag{"host_x": tokX, "host_y": tokY}}
	parts, err := prepareDaemon(context.Background(), filepath.Join(t.TempDir(), "l.db"), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer parts.close()
	if err := parts.engine.RegisterRemoteHost(context.Background(), core.Caller{PrincipalID: localHumanPrincipal}, contract.RegisterHostRequest{HostID: "host_x", Label: "x", QuotaLimit: 2, OpenTasksLimit: 4}); err != nil {
		t.Fatal(err)
	}
	local, err := readLocalTokenFile(parts.tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	get := func(token, path string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		parts.handler.ServeHTTP(rec, req)
		var buf bytes.Buffer
		buf.ReadFrom(rec.Body)
		return rec.Code, buf.String()
	}
	for name, tc := range map[string]struct {
		token, path string
		status      int
		contains    string
	}{
		"host_x on its own path":        {tokX, "/v1/hosts/host_x/runnable", http.StatusOK, `"tasks"`},
		"host_x on host_y's path":       {tokX, "/v1/hosts/host_y/runnable", http.StatusForbidden, "host_not_bound"},
		"host_y's token for host_x":     {tokY, "/v1/hosts/host_x/runnable", http.StatusForbidden, "host_not_bound"},
		"the token file's host token":   {local.Host.Token, "/v1/hosts/host_local/runnable", http.StatusOK, `"tasks"`},
		"that token on a remote's path": {local.Host.Token, "/v1/hosts/host_x/runnable", http.StatusForbidden, "host_not_bound"},
		"the Operator token":            {local.Human.Token, "/v1/hosts/host_x/runnable", http.StatusForbidden, "wrong_credential_type"},
	} {
		if status, body := get(tc.token, tc.path); status != tc.status || !strings.Contains(body, tc.contains) {
			t.Errorf("%s: %d %s, want %d containing %q", name, status, body, tc.status, tc.contains)
		}
	}
}

// A remote credential that is also an Operator or connector one is refused when
// the daemon starts: the credential classes never overlap.
func TestPrepareDaemonRefusesARemoteTokenThatIsAnotherClass(t *testing.T) {
	db := filepath.Join(t.TempDir(), "l.db")
	first, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t)})
	if err != nil {
		t.Fatal(err)
	}
	local, err := readLocalTokenFile(first.tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	first.close()
	for name, tok := range map[string]string{"an Operator token": local.Human.Token, "a connector token": local.Connector.Token} {
		parts, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t), hostTokens: hostTokenFlag{"host_x": tok}})
		if err == nil {
			parts.close()
			t.Errorf("%s was accepted as a host credential", name)
		}
	}
}

func TestHostRunnerFlagsFailFast(t *testing.T) {
	repo := t.TempDir()
	gitIn(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "f"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-q", "-m", "c")
	t.Setenv("WOLONG_HOST_TOKEN", "")
	t.Setenv("WOLONG_TOKEN", "an-operator-token-that-is-not-a-host-credential")
	ws := filepath.Join(t.TempDir(), "ws")
	okArgs := []string{"--api", "http://127.0.0.1:1", "--host-id", "host_x", "--host-token", tokX, "--workspace-root", ws, "--repo", repo, "--verify-cmd", "true"}
	without := func(flag string) []string {
		var out []string
		for i := 0; i < len(okArgs); i++ {
			if okArgs[i] == flag {
				i++
				continue
			}
			out = append(out, okArgs[i])
		}
		return out
	}
	for _, tc := range []struct {
		name string
		cmd  []string
		code int
		msg  string
	}{
		{"no host id", without("--host-id"), 2, "requires --host-id"},
		{"no credential (WOLONG_TOKEN is not one)", without("--host-token"), 2, "requires a host credential"},
		{"no workspace root", without("--workspace-root"), 2, "requires --workspace-root"},
		{"no repository", without("--repo"), 2, "need --repo or --projects-file"},
		{"no verification", without("--verify-cmd"), 2, "--repo needs --verify-cmd"},
		{"a stub-only harness set", okArgs, 2, "at least one live harness driver"},
		{"a bad heartbeat interval", append(append([]string{}, okArgs...), "--heartbeat-interval", "0s"), 2, "--heartbeat-interval must be positive"},
		{"a positional argument", append(append([]string{}, okArgs...), "stray"), 2, "positional"},
		{"the Operator flag", append([]string{"--token", "x"}, okArgs...), 2, "not --token"},
		{"a bad API url", append(append([]string{}, without("--api")...), "--api", "not-a-url"), 2, "not an API base URL"},
	} {
		for _, name := range []string{"host-runner", "runner"} { // the alias is the same command
			var stdout, stderr bytes.Buffer
			code := Run(append(globalPrefix(tc.cmd), append([]string{name}, stripGlobal(tc.cmd)...)...), &stdout, &stderr)
			if code != tc.code || !strings.Contains(stderr.String(), tc.msg) {
				t.Errorf("%s (%s): exit %d, stderr %q; want exit %d containing %q", tc.name, name, code, stderr.String(), tc.code, tc.msg)
			}
		}
	}
}

// globalPrefix and stripGlobal split a leading global flag (--token) off a command line.
func globalPrefix(args []string) []string {
	if len(args) >= 2 && args[0] == "--token" {
		return args[:2]
	}
	return nil
}

func stripGlobal(args []string) []string {
	if len(args) >= 2 && args[0] == "--token" {
		return args[2:]
	}
	return args
}

func TestUsageNamesTheMilestone8Commands(t *testing.T) {
	var out bytes.Buffer
	usage(&out)
	for _, want := range []string{"host-runner", "(alias: runner)", "--host-token", "--host-tokens-file", "WOLONG_HOST_TOKEN", "host register"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("usage lacks %q", want)
		}
	}
}

func TestPlainHTTPBeyondLoopbackIsWarnedAbout(t *testing.T) {
	for url, want := range map[string]bool{
		"http://127.0.0.1:7420":      false,
		"http://localhost:7420":      false,
		"http://[::1]:7420":          false,
		"https://core.example:7420":  false,
		"http://core.example:7420":   true,
		"http://10.0.0.5:7420":       true,
		"http://192.168.1.2":         true,
		"not a url at all":           false,
		"http://core.internal:7420/": true,
	} {
		if got := plainHTTPBeyondLoopback(url); got != want {
			t.Errorf("%s: %v, want %v", url, got, want)
		}
	}
}

// The credential in WOLONG_HOST_TOKEN is never printed: not by -h (flag defaults),
// and not by an error about some other flag.
func TestHostRunnerNeverEchoesTheCredentialFromTheEnvironment(t *testing.T) {
	const secret = "s3cr3t-host-credential-0123456789"
	t.Setenv("WOLONG_HOST_TOKEN", secret)
	for name, args := range map[string][]string{
		"-h":               {"host-runner", "-h"},
		"--help":           {"runner", "--help"},
		"an unknown flag":  {"host-runner", "--no-such-flag"},
		"a bad value":      {"host-runner", "--heartbeat-interval", "soon"},
		"a missing option": {"host-runner", "--host-id", "host_x"},
	} {
		var stdout, stderr bytes.Buffer
		Run(args, &stdout, &stderr)
		if strings.Contains(stdout.String(), secret) || strings.Contains(stderr.String(), secret) {
			t.Errorf("%s printed the credential:\n%s\n%s", name, stdout.String(), stderr.String())
		}
	}
	// and the environment is still honoured when no flag is given
	var stdout, stderr bytes.Buffer
	code := Run([]string{"host-runner", "--host-id", "host_x", "--workspace-root", t.TempDir()}, &stdout, &stderr)
	if code != 2 || strings.Contains(stderr.String(), "requires a host credential") {
		t.Errorf("the credential of the environment was not read: exit %d: %s", code, stderr.String())
	}
}

// No credential may speak for two hosts: a remote token that is host_local's (from
// the token file), or another remote host's, is refused.
func TestNoCredentialSpeaksForTwoHosts(t *testing.T) {
	db := filepath.Join(t.TempDir(), "l.db")
	first, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t)})
	if err != nil {
		t.Fatal(err)
	}
	local, err := readLocalTokenFile(first.tokenPath)
	if err != nil {
		t.Fatal(err)
	}
	first.close()
	parts, err := prepareDaemon(context.Background(), db, daemonOptions{bootstrap: true, hosts: hostOptionsWithWorkspace(t), hostTokens: hostTokenFlag{"host_x": local.Host.Token}})
	if err == nil || !strings.Contains(err.Error(), "host_local") {
		if parts != nil {
			parts.close()
		}
		t.Fatalf("host_local's own token accepted for host_x: %v", err)
	}
	if _, err := withRemoteHostTokens(map[string][]string{"tok": {"host_a"}}, map[string]string{"host_b": "tok"}); err == nil {
		t.Error("a token bound to host_a was bound to host_b as well")
	}
	if got, err := withRemoteHostTokens(map[string][]string{"tok": {"host_a"}}, map[string]string{"host_b": "other"}); err != nil || len(got) != 2 || got["tok"][0] != "host_a" {
		t.Errorf("distinct credentials: %v %v", got, err)
	}
	// on the command line, through the daemon's own flags
	other := "token-of-another-host-0123456789a"
	if code, stderr := serveExit(t, "--host-token", "host_x="+other, "--host-token", "host_y="+other); code != 2 || !strings.Contains(stderr, "the same credential") {
		t.Errorf("one token for two hosts on the command line: exit %d %q", code, stderr)
	}
}
