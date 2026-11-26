package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	viewpkg "github.com/duchoang/wolong/internal/view"
)

func runM4CLI(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	code := Run(args, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

type capturedIngress struct {
	mu       sync.Mutex
	signals  []contract.NormalizedSignal
	auths    []string
	queries  []string
	requests int
}

func (c *capturedIngress) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/ingress/signals" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var sig contract.NormalizedSignal
	if err := json.NewDecoder(r.Body).Decode(&sig); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	c.mu.Lock()
	c.requests++
	c.signals = append(c.signals, sig)
	c.auths = append(c.auths, r.Header.Get("Authorization"))
	c.queries = append(c.queries, r.URL.RawQuery)
	c.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"duplicate":false,"created":true,"taskId":"task_m4","decisionId":"dec_m4","gateReason":"no_start_policy"}`)
}

func (c *capturedIngress) snapshot() ([]contract.NormalizedSignal, []string, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]contract.NormalizedSignal(nil), c.signals...), append([]string(nil), c.auths...), append([]string(nil), c.queries...)
}

func TestM4IngestSignalDirectFlags(t *testing.T) {
	capture := &capturedIngress{}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	defer server.Close()

	code, stdout, stderr := runM4CLI(
		"ingest-signal",
		"--title", "Fix payment reconciliation",
		"--body", "Investigate the failed webhook and reconcile the ledger.",
		"--ref", "PAY-184",
		"--project", "proj_payments",
		"--kind", "work_updated",
		"--connection", "conn_ops",
		"--actor", "operator-7",
		"--source-event-id", "cli-source-1",
		"--api", server.URL,
		"--token", "test-token",
	)
	if code != 0 {
		t.Fatalf("direct ingest exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"signal accepted", "sourceEventId: cli-source-1", "created: true", "taskId: task_m4"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("direct ingest output lacks %q:\n%s", want, stdout)
		}
	}
	signals, auths, queries := capture.snapshot()
	if len(signals) != 1 {
		t.Fatalf("captured %d signals, want 1", len(signals))
	}
	sig := signals[0]
	if sig.SchemaVersion != contract.SchemaVersion || sig.EnvelopeType != contract.EnvelopeNormalizedSignal {
		t.Fatalf("not a canonical NormalizedSignal envelope: %+v", sig)
	}
	if sig.ConnectionID != "conn_ops" || sig.SourceEventID != "cli-source-1" {
		t.Fatalf("connection/source ids unexpected: %+v", sig)
	}
	if sig.ExternalRef.Kind != "issue" || sig.ExternalRef.ID != "PAY-184" {
		t.Fatalf("external ref unexpected: %+v", sig.ExternalRef)
	}
	if sig.SignalKind != contract.WorkUpdated {
		t.Fatalf("signalKind=%q", sig.SignalKind)
	}
	if sig.Actor.ExternalActorID != "operator-7" || sig.Actor.VerifiedByPlatform {
		t.Fatalf("actor unexpected: %+v", sig.Actor)
	}
	if sig.UntrustedPayload.Title != "Fix payment reconciliation" || sig.UntrustedPayload.Body == "" {
		t.Fatalf("payload unexpected: %+v", sig.UntrustedPayload)
	}
	if got := sig.UntrustedPayload.Metadata["projectId"]; got != "proj_payments" {
		t.Fatalf("metadata projectId=%q", got)
	}
	if auths[0] != "Bearer test-token" {
		t.Fatalf("Authorization header=%q", auths[0])
	}
	if strings.Contains(queries[0], "token=") {
		t.Fatalf("token leaked into query string: %q", queries[0])
	}
	if sig.OccurredAt == "" || sig.ReceivedAt == "" {
		t.Fatalf("timestamps were not populated: %+v", sig)
	}
}

func TestM4IngestSignalGeneratedSourceEventIDsAreUnique(t *testing.T) {
	capture := &capturedIngress{}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	defer server.Close()
	for i := 0; i < 2; i++ {
		code, _, stderr := runM4CLI("ingest-signal", "--title", "Generated id", "--ref", "GEN-1", "--api", server.URL, "--token", "test-token")
		if code != 0 {
			t.Fatalf("generated-id ingest %d exit %d: %s", i, code, stderr)
		}
	}
	signals, _, _ := capture.snapshot()
	if len(signals) != 2 || signals[0].SourceEventID == "" || signals[1].SourceEventID == "" {
		t.Fatalf("missing generated source event ids: %+v", signals)
	}
	if signals[0].SourceEventID == signals[1].SourceEventID {
		t.Fatalf("generated source event id reused: %q", signals[0].SourceEventID)
	}
	if signals[0].ConnectionID != localConnectionID || signals[0].Actor.ExternalActorID != "cli-operator" || signals[0].SignalKind != contract.WorkRequested {
		t.Fatalf("direct defaults unexpected: %+v", signals[0])
	}
	if got := signals[0].UntrustedPayload.Metadata["projectId"]; got != localProjectID {
		t.Fatalf("default direct metadata projectId=%q, want %q", got, localProjectID)
	}
}

func TestM4IngestSignalRejectsInvalidAndConflictingFlags(t *testing.T) {
	capture := &capturedIngress{}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	defer server.Close()
	cases := [][]string{
		{"ingest-signal", "--title", "x", "--ref", "R-1", "--kind", "not_a_kind", "--api", server.URL},
		{"ingest-signal", "--title", "x", "--ref", "R-1", "--file", "signal.json", "--api", server.URL},
		{"ingest-signal", "--title", "x", "--ref", "R-1", "--sample", "--api", server.URL},
		{"ingest-signal", "--title", "x", "--api", server.URL},
	}
	for _, args := range cases {
		code, _, stderr := runM4CLI(args...)
		if code != 2 {
			t.Fatalf("wolong %s exit %d, want 2\nstderr:\n%s", strings.Join(args, " "), code, stderr)
		}
		if !strings.Contains(stderr, "error:") {
			t.Fatalf("wolong %s stderr lacks an error:\n%s", strings.Join(args, " "), stderr)
		}
	}
	signals, _, _ := capture.snapshot()
	if len(signals) != 0 {
		t.Fatalf("invalid invocations reached the server: %+v", signals)
	}
}

func TestM4IngestSignalSampleAndFileRemainSupported(t *testing.T) {
	capture := &capturedIngress{}
	server := httptest.NewServer(http.HandlerFunc(capture.handler))
	defer server.Close()

	code, _, stderr := runM4CLI("ingest-signal", "--api", server.URL, "--token", "test-token")
	if code != 0 {
		t.Fatalf("default sample ingest exit %d: %s", code, stderr)
	}
	sig, err := sampleSignal()
	if err != nil {
		t.Fatal(err)
	}
	sig.SourceEventID = "file-source-1"
	raw, err := json.Marshal(sig)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "signal.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := runM4CLI("ingest-signal", "--file", path, "--api", server.URL, "--token", "test-token")
	if code != 0 {
		t.Fatalf("file ingest exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "sourceEventId: file-source-1") {
		t.Fatalf("file ingest output unexpected:\n%s", stdout)
	}
	signals, _, _ := capture.snapshot()
	if len(signals) != 2 {
		t.Fatalf("captured %d signals, want 2", len(signals))
	}
	if signals[0].UntrustedPayload.Metadata["origin"] != "wolong ingest-signal --sample" {
		t.Fatalf("default invocation was not the preserved sample: %+v", signals[0])
	}
	if signals[1].SourceEventID != "file-source-1" || signals[1].UntrustedPayload.Title != sig.UntrustedPayload.Title {
		t.Fatalf("--file envelope changed in transit: %+v", signals[1])
	}
}

type tailStub struct {
	mu      sync.Mutex
	lines   []viewpkg.TailLine
	queries []string
	auths   []string
}

func (s *tailStub) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/tasks/task_1/tail" {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	s.queries = append(s.queries, r.URL.RawQuery)
	s.auths = append(s.auths, r.Header.Get("Authorization"))
	lines := append([]viewpkg.TailLine(nil), s.lines...)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(viewpkg.TailView{
		Version: viewpkg.TailVersion, TaskID: "task_1", SeatID: "seat_lead", HostID: "host_1",
		LifecycleTier: "ACTIVE", Availability: viewpkg.TailAvailable, Lines: lines,
	})
}

func (s *tailStub) add(line viewpkg.TailLine) {
	s.mu.Lock()
	s.lines = append(s.lines, line)
	s.mu.Unlock()
}

func (s *tailStub) snapshot() ([]string, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.queries...), append([]string(nil), s.auths...)
}

func TestM4TailOneShotAndJSON(t *testing.T) {
	stub := &tailStub{lines: []viewpkg.TailLine{
		{At: 1000, Kind: "fact", Text: "inspected tests", Seq: 1},
		{At: 2000, Kind: "decision_opened", Text: "raised dec_1", Seq: 2},
	}}
	server := httptest.NewServer(http.HandlerFunc(stub.serveHTTP))
	defer server.Close()

	code, stdout, stderr := runM4CLI("tail", "task_1/seat_lead", "--api", server.URL, "--token", "tail-token")
	if code != 0 {
		t.Fatalf("tail exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{
		"taskId: task_1", "seatId: seat_lead", "hostId: host_1", "lifecycleTier: ACTIVE", "availability: available",
		`1970-01-01T00:00:01Z fact "inspected tests"`, `1970-01-01T00:00:02Z decision_opened "raised dec_1"`,
	} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("tail output lacks %q:\n%s", want, stdout)
		}
	}
	queries, auths := stub.snapshot()
	if len(queries) != 1 || !strings.Contains(queries[0], "seat=seat_lead") {
		t.Fatalf("tail queries=%v", queries)
	}
	if auths[0] != "Bearer tail-token" || strings.Contains(queries[0], "token=") {
		t.Fatalf("tail authentication wrong: auth=%v query=%v", auths, queries)
	}

	code, raw, stderr := runM4CLI("tail", "task_1", "--seat", "seat_lead", "--json", "--api", server.URL, "--token", "tail-token")
	if code != 0 {
		t.Fatalf("tail --json exit %d: %s", code, stderr)
	}
	var decoded viewpkg.TailView
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatalf("tail --json is not TailView JSON: %v\n%s", err, raw)
	}
	if decoded.TaskID != "task_1" || len(decoded.Lines) != 2 {
		t.Fatalf("tail --json decoded unexpectedly: %+v", decoded)
	}
}

func TestM4TailRejectsConflictingSeatFlags(t *testing.T) {
	code, _, stderr := runM4CLI("tail", "task_1/seat_a", "--seat", "seat_b")
	if code != 2 || !strings.Contains(stderr, "conflicting seat") {
		t.Fatalf("conflicting seats exit %d stderr:\n%s", code, stderr)
	}
}

func TestM4TailFollowRefreshesDedupesAndCancels(t *testing.T) {
	stub := &tailStub{lines: []viewpkg.TailLine{
		{At: 1000, Kind: "fact", Text: "first", Seq: 1},
		{At: 2000, Kind: "fact", Text: "second", Seq: 2},
	}}
	events := make(chan string, 2)
	connected := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/tasks/task_1/tail", stub.serveHTTP)
	mux.HandleFunc("/v1/view/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tail-token" || strings.Contains(r.URL.RawQuery, "token=") {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		closeOnce := sync.Once{}
		closeOnce.Do(func() { close(connected) })
		for {
			select {
			case frame := <-events:
				fmt.Fprint(w, frame)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- runTailContext(ctx, []string{"task_1", "-f", "--api", server.URL, "--token", "tail-token"}, globalOptions{}, stdout, stderr)
	}()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("tail follow did not subscribe to view events")
	}
	waitFor(t, 3*time.Second, "initial tail lines", func() bool {
		out := stdout.String()
		return strings.Contains(out, `"first"`) && strings.Contains(out, `"second"`)
	})

	stub.add(viewpkg.TailLine{At: 3000, Kind: "fact", Text: "third", Seq: 3})
	events <- "id: 9\n: keepalive\n\nevent: view_changed\ndata: {\"version\":1,\"snapshotEtag\":\"etag-tail-2\",\"seq\":9}\n\n"
	waitFor(t, 3*time.Second, "followed tail line", func() bool { return strings.Contains(stdout.String(), `"third"`) })
	out := stdout.String()
	for _, line := range []string{`"first"`, `"second"`, `"third"`} {
		if got := strings.Count(out, line); got != 1 {
			t.Fatalf("tail output contains %s %d times, want 1:\n%s", line, got, out)
		}
	}
	queries, _ := stub.snapshot()
	if len(queries) < 2 || !strings.Contains(queries[len(queries)-1], "afterSeq=2") {
		t.Fatalf("follow refetch queries lack afterSeq=2: %v", queries)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("cancelled tail follow exit %d stderr:\n%s", code, stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("tail follow did not exit promptly after cancellation")
	}
}

func m4ViewDoc(etag, title string) viewpkg.Doc {
	return viewpkg.Doc{
		Version: viewpkg.Version, GeneratedAt: 1_000_000, SnapshotEtag: etag,
		Principal: viewpkg.Principal{PrincipalID: "usr_test", PrincipalKind: "human"},
		Summary:   viewpkg.Summary{TasksActive: 1, OpenDecisions: 1, HostsOnline: 1},
		Board: viewpkg.Board{Rows: []viewpkg.Row{{
			TaskID: "task_1", ProjectID: "proj_1", Title: title, Status: "active", LifecycleTier: "ACTIVE", HomeHostID: "host_1",
		}}},
		DecisionInbox: []viewpkg.InboxItem{{DecisionID: "dec_1", TaskID: "task_1", Summary: "decide"}},
		Hosts:         []viewpkg.Host{{HostID: "host_1", Status: "online"}},
		Alerts:        []viewpkg.Alert{{AlertID: "alert_1", Kind: "delivery_uncertain", SubjectID: "del_1"}},
		Details:       map[string]viewpkg.TaskDetail{},
	}
}

type topStub struct {
	mu           sync.Mutex
	doc          viewpkg.Doc
	viewRequests int
}

func (s *topStub) serveView(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer top-token" || strings.Contains(r.URL.RawQuery, "token=") {
		http.Error(w, "bad auth", http.StatusUnauthorized)
		return
	}
	s.mu.Lock()
	s.viewRequests++
	doc := s.doc
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(doc)
}

func (s *topStub) update(doc viewpkg.Doc) {
	s.mu.Lock()
	s.doc = doc
	s.mu.Unlock()
}

func (s *topStub) requests() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewRequests
}

func TestM4TopOnceRendersSummaryWithoutANSI(t *testing.T) {
	stub := &topStub{doc: m4ViewDoc("etag-one", "before")}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/view" {
			stub.serveView(w, r)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	code, stdout, stderr := runM4CLI("top", "--once", "--api", server.URL, "--token", "top-token")
	if code != 0 {
		t.Fatalf("top --once exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"snapshotEtag: etag-one", "hosts: 1 tasks: 1 decisions: 1 alerts: 1", "principal: usr_test (human)", "TASK ID"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("top --once output lacks %q:\n%s", want, stdout)
		}
	}
	if strings.Contains(stdout, "\x1b[") {
		t.Fatalf("non-TTY top output contains ANSI escapes:\n%q", stdout)
	}
	if stub.requests() != 1 {
		t.Fatalf("top --once fetched view %d times", stub.requests())
	}
}

func TestM4TopLiveRefreshesAfterTenSecondsAndCancels(t *testing.T) {
	stub := &topStub{doc: m4ViewDoc("etag-one", "before")}
	events := make(chan string, 2)
	connected := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/view", stub.serveView)
	mux.HandleFunc("/v1/view/events", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer top-token" || strings.Contains(r.URL.RawQuery, "token=") {
			http.Error(w, "bad auth", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(connected)
		for {
			select {
			case frame := <-events:
				fmt.Fprint(w, frame)
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			case <-r.Context().Done():
				return
			}
		}
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &lockedBuffer{}, &lockedBuffer{}
	done := make(chan int, 1)
	go func() {
		done <- runTopContext(ctx, []string{"--api", server.URL, "--token", "top-token"}, globalOptions{}, stdout, stderr)
	}()
	select {
	case <-connected:
	case <-time.After(3 * time.Second):
		t.Fatal("top did not subscribe to view events")
	}
	waitFor(t, 3*time.Second, "initial top frame", func() bool { return strings.Contains(stdout.String(), "snapshotEtag: etag-one") })

	// The ordinary API client has a 10s overall timeout. Keeping the SSE stream
	// alive past that boundary proves the streaming path does not inherit it.
	time.Sleep(10*time.Second + 150*time.Millisecond)
	stub.update(m4ViewDoc("etag-two", "after"))
	events <- "id: 22\n: keepalive\n\nevent: view_changed\ndata: {\"version\":1,\"snapshotEtag\":\"etag-two\",\"seq\":22}\n\n"
	waitFor(t, 3*time.Second, "refreshed top frame", func() bool { return strings.Contains(stdout.String(), "snapshotEtag: etag-two") })
	out := stdout.String()
	if !strings.Contains(out, `"after"`) {
		t.Fatalf("refreshed top frame lacks updated row title:\n%s", out)
	}
	if strings.Contains(out, "\x1b[") {
		t.Fatalf("non-TTY live top output contains ANSI escapes:\n%q", out)
	}
	if got := stub.requests(); got < 2 {
		t.Fatalf("top fetched view %d times, want at least 2", got)
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("cancelled top exit %d stderr:\n%s", code, stderr.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("top did not exit promptly after cancellation")
	}
}

func TestM4ConfigGetAndPut(t *testing.T) {
	var mu sync.Mutex
	var paths, auths, queries []string
	var putBodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.Path)
		auths = append(auths, r.Header.Get("Authorization"))
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/config/connections":
			_ = json.NewEncoder(w).Encode(configListResponse{
				Version: contract.ConfigVersion, Resource: contract.ResourceConnections,
				Connections: []contract.ConfigGetResponse{{
					Version: contract.ConfigVersion, Resource: contract.ResourceConnections, ResourceKey: "conn_1", ConfigRev: 4, EffectiveRev: 3,
					Effective: json.RawMessage(`{"enabled":true}`),
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/config/connections/conn_1":
			_ = json.NewEncoder(w).Encode(contract.ConfigGetResponse{
				Version: contract.ConfigVersion, Resource: contract.ResourceConnections, ResourceKey: "conn_1", ConfigRev: 4, EffectiveRev: 3,
				Effective: json.RawMessage(`{"enabled":true,"targetChannelId":"C_OPS"}`),
				Pending: []contract.PendingConfigChange{{
					ConfigRev: 4, Direction: contract.DirectionLateral, Config: json.RawMessage(`{"enabled":false}`), ProposedBy: "usr_test", ProposedAt: 1000,
				}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/v1/config/routing":
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			mu.Lock()
			putBodies = append(putBodies, body)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(contract.ConfigPutResponse{
				Version: contract.ConfigVersion, Resource: contract.ResourceRouting, ResourceKey: contract.DefaultConfigKey,
				ConfigRev: 3, Direction: contract.DirectionLateral, Status: contract.ApplyNextBoundary,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	code, stdout, stderr := runM4CLI("config", "get", "connections", "--key", "conn_1", "--api", server.URL, "--token", "config-token")
	if code != 0 {
		t.Fatalf("config get exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"resource: connections", "resourceKey: conn_1", "configRev: 4", "effectiveRev: 3", `"targetChannelId": "C_OPS"`, "pending: 1", "direction: lateral"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("config get output lacks %q:\n%s", want, stdout)
		}
	}
	code, stdout, stderr = runM4CLI("config", "get", "connections", "--api", server.URL, "--token", "config-token")
	if code != 0 {
		t.Fatalf("config connections list exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "connections: 1") || !strings.Contains(stdout, "resourceKey: conn_1") {
		t.Fatalf("config connections list output unexpected:\n%s", stdout)
	}

	payloadPath := filepath.Join(t.TempDir(), "routing.json")
	if err := os.WriteFile(payloadPath, []byte(`{"routes":[{"role":"lead","driverId":"claude-code"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = runM4CLI("config", "put", "routing", "--expected-rev", "2", "--file", payloadPath, "--reason", "route leads", "--api", server.URL, "--token", "config-token")
	if code != 0 {
		t.Fatalf("config put --file exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"config routing/default accepted at revision 3", "direction: lateral", "status: accepted_next_boundary"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("config put output lacks %q:\n%s", want, stdout)
		}
	}
	code, _, stderr = runM4CLI("config", "put", "routing", "--expected-rev", "2", "--json", `{"routes":[]}`, "--api", server.URL, "--token", "config-token")
	if code != 0 {
		t.Fatalf("config put --json exit %d: %s", code, stderr)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 4 || paths[0] != "GET /v1/config/connections/conn_1" || paths[1] != "GET /v1/config/connections" || paths[2] != "PUT /v1/config/routing" || paths[3] != "PUT /v1/config/routing" {
		t.Fatalf("config request paths unexpected: %v", paths)
	}
	for i, auth := range auths {
		if auth != "Bearer config-token" || strings.Contains(queries[i], "token=") {
			t.Fatalf("config auth/query %d wrong: auth=%q query=%q", i, auth, queries[i])
		}
	}
	if len(putBodies) != 2 {
		t.Fatalf("captured %d put bodies", len(putBodies))
	}
	if putBodies[0]["expectedConfigRev"] != float64(2) || putBodies[0]["reason"] != "route leads" {
		t.Fatalf("put body missing revision or reason: %+v", putBodies[0])
	}
	config, ok := putBodies[0]["config"].(map[string]any)
	if !ok || len(config["routes"].([]any)) != 1 {
		t.Fatalf("put file payload did not reach server: %+v", putBodies[0])
	}
	if got := putBodies[1]["config"].(map[string]any)["routes"].([]any); len(got) != 0 {
		t.Fatalf("put --json payload did not reach server: %+v", putBodies[1])
	}
}

func TestM4ConfigPutConflictAndValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		fmt.Fprint(w, `{"error":{"kind":"conflict","code":"revision_mismatch","message":"config revision mismatch"}}`)
	}))
	defer server.Close()
	code, _, stderr := runM4CLI("config", "put", "policy", "--expected-rev", "1", "--json", `{"hostQuotas":[],"blastRadiusRules":[]}`, "--api", server.URL, "--token", "config-token")
	if code != 1 || !strings.Contains(stderr, "409 Conflict") || !strings.Contains(stderr, "revision_mismatch") {
		t.Fatalf("config conflict exit %d stderr:\n%s", code, stderr)
	}

	server.Close()
	code, _, stderr = runM4CLI("config", "put", "policy", "--expected-rev", "1", "--file", "a.json", "--json", `{}`)
	if code != 2 || !strings.Contains(stderr, "exactly one") {
		t.Fatalf("conflicting payload flags exit %d stderr:\n%s", code, stderr)
	}
	code, _, stderr = runM4CLI("config", "put", "policy", "--json", `{}`)
	if code != 2 || !strings.Contains(stderr, "--expected-rev") {
		t.Fatalf("missing expected revision exit %d stderr:\n%s", code, stderr)
	}
	code, _, stderr = runM4CLI("config", "put", "connections", "--expected-rev", "1", "--json", `{}`)
	if code != 2 || !strings.Contains(stderr, "--key") {
		t.Fatalf("unkeyed connections put exit %d stderr:\n%s", code, stderr)
	}
}
