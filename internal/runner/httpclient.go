package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/harness"
)

// Bounds of one HTTP exchange with Core.
const (
	httpTimeout      = 60 * time.Second
	maxResponseBytes = 32 << 20
)

// HTTPClient is the CoreClient of a runner that is not in Core's process: every
// call is one request to /v1/hosts/{hostId}/... authenticated with the host
// credential (a bearer token bound to that hostId). It carries no Operator or
// connector credential and has no use for one: those are other surfaces.
type HTTPClient struct {
	base   string
	hostID string
	token  string
	hc     *http.Client
}

var _ CoreClient = (*HTTPClient)(nil)

// NewHTTPClient returns the client of host hostID against the API at baseURL.
// An empty URL, host or token is refused: the call would only fail later, less clearly.
func NewHTTPClient(baseURL, hostID, token string) (*HTTPClient, error) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	u, err := url.Parse(baseURL)
	switch {
	case err != nil || u.Scheme == "" || u.Host == "":
		return nil, fmt.Errorf("runner: %q is not an API base URL", baseURL)
	case strings.TrimSpace(hostID) == "" || strings.ContainsAny(hostID, "/?#% "):
		return nil, fmt.Errorf("runner: %q is not a host id", hostID)
	case strings.TrimSpace(token) == "":
		return nil, errors.New("runner: a host token is required")
	}
	return &HTTPClient{base: baseURL, hostID: hostID, token: token, hc: &http.Client{Timeout: httpTimeout}}, nil
}

// do sends one request and decodes a 2xx answer into out (nil: ignore it). A
// non-2xx answer becomes the *contract.CoreError its envelope carries; an answer
// that is not an envelope (a proxy, a crash) becomes an internal one that says
// what was received, so a caller never has to string-match a transport failure.
func (c *HTTPClient) do(ctx context.Context, method, path string, query url.Values, in, out any) error {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("runner: encode request: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	target := c.base + "/v1/hosts/" + url.PathEscape(c.hostID) + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("runner: read %s %s answer: %w", method, path, err)
	}
	if len(raw) > maxResponseBytes {
		return fmt.Errorf("runner: %s %s answer exceeds %d bytes", method, path, maxResponseBytes)
	}
	if resp.StatusCode/100 != 2 {
		var env contract.ErrorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Error.Kind != "" && env.Error.Code != "" {
			e := env.Error
			return &e
		}
		kind := contract.ErrInternal
		if resp.StatusCode == http.StatusUnauthorized {
			kind = contract.ErrUnauthenticated
		}
		return &contract.CoreError{Kind: kind, Code: "http_" + strconv.Itoa(resp.StatusCode), Message: clip(string(raw), 200)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("runner: decode %s %s answer: %w", method, path, err)
	}
	return nil
}

func (c *HTTPClient) Heartbeat(ctx context.Context, hb contract.HostHeartbeat) (contract.HostHeartbeatAck, error) {
	var ack contract.HostHeartbeatAck
	err := c.do(ctx, http.MethodPost, "/heartbeat", nil, hb, &ack)
	return ack, err
}

func (c *HTTPClient) ConfirmHostStopped(ctx context.Context, sc contract.StopConfirmation) error {
	return c.do(ctx, http.MethodPost, "/stop-confirmations", nil, sc, nil)
}

func (c *HTTPClient) ReportCheckpoint(ctx context.Context, rep contract.CheckpointReport) (string, error) {
	var out struct {
		CheckpointID string `json:"checkpointId"`
	}
	err := c.do(ctx, http.MethodPost, "/checkpoints", nil, rep, &out)
	return out.CheckpointID, err
}

func (c *HTTPClient) ListRunnableTasks(ctx context.Context) ([]contract.RunnableTask, error) {
	var out contract.RunnableTasksResponse
	err := c.do(ctx, http.MethodGet, "/runnable", nil, nil, &out)
	return out.Tasks, err
}

func (c *HTTPClient) ListPlacedSeats(ctx context.Context) ([]contract.PlacedSeat, error) {
	var out contract.PlacedSeatsResponse
	err := c.do(ctx, http.MethodGet, "/seats", nil, nil, &out)
	return out.Seats, err
}

func (c *HTTPClient) DispatchReadOnlySeat(ctx context.Context, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
	var out contract.SeatSlot
	err := c.do(ctx, http.MethodPost, "/seats/dispatch", nil, req, &out)
	return out, err
}

func (c *HTTPClient) ReleaseSeat(ctx context.Context, slotID string) error {
	return c.do(ctx, http.MethodPost, "/seats/"+url.PathEscape(slotID)+"/release", nil, nil, nil)
}

func (c *HTTPClient) ReleaseTaskSeat(ctx context.Context, taskID, seatID string) error {
	return c.do(ctx, http.MethodPost, "/tasks/"+url.PathEscape(taskID)+"/seats/"+url.PathEscape(seatID)+"/release", nil, nil, nil)
}

func (c *HTTPClient) ReleaseReadOnlySlots(ctx context.Context) (int, error) {
	var out contract.ReleaseSeatsResponse
	err := c.do(ctx, http.MethodPost, "/seats/release-read-only", nil, nil, &out)
	return out.Released, err
}

func (c *HTTPClient) AdmitSeat(ctx context.Context, taskID, driverID string, a harness.Authority) error {
	return c.do(ctx, http.MethodPost, "/seats/admit", nil, contract.SeatAdmitRequest{
		TaskID: taskID, DriverID: driverID,
		Authority: contract.SeatAuthority{ReadOnly: a.ReadOnly, WriteScope: a.WriteScope, ToolAllowlist: a.ToolAllowlist},
	}, nil)
}

func (c *HTTPClient) AcquireLeadSlot(ctx context.Context, leaseEpoch int, taskID string) error {
	return c.do(ctx, http.MethodPost, "/lead/acquire", nil, contract.LeadAcquireRequest{TaskID: taskID, LeaseEpoch: leaseEpoch}, nil)
}

func (c *HTTPClient) RecordSeatActivity(ctx context.Context, taskID, seatID, kind, summary string) error {
	return c.do(ctx, http.MethodPost, "/activity", nil, contract.SeatActivityRequest{TaskID: taskID, SeatID: seatID, Kind: kind, Summary: summary}, nil)
}

func (c *HTTPClient) RecordCompletionFacts(ctx context.Context, leaseEpoch int, taskID string, f contract.CompletionFacts) (contract.BlastRadiusEvaluation, error) {
	var out contract.BlastRadiusEvaluation
	err := c.do(ctx, http.MethodPost, "/facts", nil, contract.CompletionFactsRequest{TaskID: taskID, LeaseEpoch: leaseEpoch, Facts: f}, &out)
	return out, err
}

func (c *HTTPClient) RecordCycleFailure(ctx context.Context, req contract.CycleFailureRequest) (contract.CycleFailureResponse, error) {
	var out contract.CycleFailureResponse
	err := c.do(ctx, http.MethodPost, "/failures", nil, req, &out)
	return out, err
}

func (c *HTTPClient) EscalateExhaustedRetries(ctx context.Context, req contract.EscalationRequest) (string, error) {
	var out contract.EscalationResponse
	err := c.do(ctx, http.MethodPost, "/escalations", nil, req, &out)
	return out.DecisionID, err
}

func (c *HTTPClient) CompleteTask(ctx context.Context, leaseEpoch int, taskID string) error {
	return c.do(ctx, http.MethodPost, "/complete", nil, contract.CompleteTaskRequest{TaskID: taskID, LeaseEpoch: leaseEpoch}, nil)
}

func (c *HTTPClient) CompleteTaskDelivered(ctx context.Context, req contract.CompleteTaskRequest) error {
	return c.do(ctx, http.MethodPost, "/complete", nil, req, nil)
}

func (c *HTTPClient) EscalateBlocked(ctx context.Context, req contract.EscalateBlockedRequest) (string, error) {
	var out contract.EscalateBlockedResponse
	err := c.do(ctx, http.MethodPost, "/blocked", nil, req, &out)
	return out.DecisionID, err
}

func (c *HTTPClient) RecordSeatUsage(ctx context.Context, req contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error) {
	var out contract.RecordSeatUsageResponse
	err := c.do(ctx, http.MethodPost, "/usage", nil, req, &out)
	return out, err
}

func (c *HTTPClient) RecordReviewVerdict(ctx context.Context, req contract.ReviewVerdictRequest) error {
	return c.do(ctx, http.MethodPost, "/reviews", nil, req, nil)
}

func (c *HTTPClient) ListReviewVerdicts(ctx context.Context, taskID string, leaseEpoch int, commitSHA string) ([]contract.ReviewRecord, error) {
	var out contract.ReviewVerdictsResponse
	q := url.Values{"epoch": {strconv.Itoa(leaseEpoch)}, "commit": {commitSHA}}
	err := c.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(taskID)+"/reviews", q, nil, &out)
	return out.Reviews, err
}

func (c *HTTPClient) RecordAssumption(ctx context.Context, in contract.AssumptionInput) (contract.Assumption, error) {
	var out contract.Assumption
	err := c.do(ctx, http.MethodPost, "/assumptions", nil, in, &out)
	return out, err
}

func (c *HTTPClient) OpenHostDecision(ctx context.Context, in contract.HostDecisionInput) (contract.HostDecisionResponse, error) {
	var out contract.HostDecisionResponse
	err := c.do(ctx, http.MethodPost, "/decisions", nil, in, &out)
	return out, err
}

func (c *HTTPClient) OpenHostDecisions(ctx context.Context, in contract.HostDecisionBatch) (contract.HostDecisionBatchResponse, error) {
	var out contract.HostDecisionBatchResponse
	err := c.do(ctx, http.MethodPost, "/decisions/batch", nil, in, &out)
	return out, err
}

func (c *HTTPClient) EffectiveRouting(ctx context.Context) (contract.RoutingConfig, error) {
	var out contract.RoutingConfig
	err := c.do(ctx, http.MethodGet, "/routing", nil, nil, &out)
	return out, err
}

func (c *HTTPClient) EffectivePolicy(ctx context.Context) (contract.PolicyConfig, error) {
	var out contract.PolicyConfig
	err := c.do(ctx, http.MethodGet, "/policy", nil, nil, &out)
	return out, err
}
