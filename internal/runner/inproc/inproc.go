// Package inproc is the runner.CoreClient of a host whose Core is in the same
// process: the single-host `wolong serve --repo ...`, and the tests of the
// runner. It forwards every call to the host-scoped methods of core.Engine, the
// very ones the /v1/hosts/{hostId}/... API routes call, so a runner behaves the
// same whether Core is next to it or across a network. It lives outside
// internal/runner on purpose: the runner itself never imports Core.
package inproc

import (
	"context"
	"errors"

	"github.com/duchoang/wolong/internal/contract"
	"github.com/duchoang/wolong/internal/core"
	"github.com/duchoang/wolong/internal/harness"
)

// Client is a runner.CoreClient bound to one host of an in-process engine.
type Client struct {
	e    *core.Engine
	host string
}

// New returns the client of host hostID against engine e.
func New(e *core.Engine, hostID string) *Client { return &Client{e: e, host: hostID} }

// wire turns a Core failure into the structured error that travels over HTTP, so
// a runner matches on one error type whichever client it holds. Anything that is
// not a Core refusal (a cancelled context, a database failure) is returned as is.
func wire(err error) error {
	var ce *core.Error
	if errors.As(err, &ce) {
		return &contract.CoreError{Kind: contract.ErrorKind(ce.Kind.String()), Code: ce.Code, Message: ce.Message}
	}
	return err
}

func (c *Client) Heartbeat(ctx context.Context, hb contract.HostHeartbeat) (contract.HostHeartbeatAck, error) {
	ack, err := c.e.HostHeartbeat(ctx, c.host, hb)
	return ack, wire(err)
}

func (c *Client) ConfirmHostStopped(ctx context.Context, sc contract.StopConfirmation) error {
	return wire(c.e.ConfirmHostStopped(ctx, c.host, sc))
}

func (c *Client) ReportCheckpoint(ctx context.Context, rep contract.CheckpointReport) (string, error) {
	id, err := c.e.ReportCheckpoint(ctx, c.host, rep)
	return id, wire(err)
}

func (c *Client) ListRunnableTasks(ctx context.Context) ([]contract.RunnableTask, error) {
	t, err := c.e.ListRunnableTasks(ctx, c.host)
	return t, wire(err)
}

func (c *Client) ListPlacedSeats(ctx context.Context) ([]contract.PlacedSeat, error) {
	s, err := c.e.ListPlacedSeats(ctx, c.host)
	return s, wire(err)
}

func (c *Client) DispatchReadOnlySeat(ctx context.Context, req contract.SeatDispatchRequest) (contract.SeatSlot, error) {
	s, err := c.e.DispatchReadOnlySeatFrom(ctx, c.host, req)
	return s, wire(err)
}

func (c *Client) ReleaseSeat(ctx context.Context, slotID string) error {
	return wire(c.e.ReleaseHostSeat(ctx, c.host, slotID))
}

func (c *Client) ReleaseTaskSeat(ctx context.Context, taskID, seatID string) error {
	return wire(c.e.ReleaseHostTaskSeat(ctx, c.host, taskID, seatID))
}

func (c *Client) ReleaseReadOnlySlots(ctx context.Context) (int, error) {
	n, err := c.e.ReleaseHostReadOnlySlots(ctx, c.host)
	return n, wire(err)
}

func (c *Client) AdmitSeat(ctx context.Context, taskID, driverID string, a harness.Authority) error {
	return wire(c.e.AdmitHostSeat(ctx, c.host, taskID, driverID, a))
}

func (c *Client) AcquireLeadSlot(ctx context.Context, leaseEpoch int, taskID string) error {
	return wire(c.e.AcquireLeadSlot(ctx, c.host, leaseEpoch, taskID))
}

// RecordSeatActivity is the one call that is NOT host-scoped: the daemon is
// Core, so it speaks for any seat of its own runner's, as it did before hosts
// could be remote. That is what lets a scout that has no route (and therefore no
// slot yet) say why on the tail; a remote host, which Core only lets speak for
// seats it holds or owns, cannot.
func (c *Client) RecordSeatActivity(ctx context.Context, taskID, seatID, kind, summary string) error {
	return wire(c.e.RecordSeatActivity(ctx, taskID, seatID, kind, summary))
}

func (c *Client) RecordCompletionFacts(ctx context.Context, leaseEpoch int, taskID string, f contract.CompletionFacts) (contract.BlastRadiusEvaluation, error) {
	ev, err := c.e.RecordCompletionFacts(ctx, c.host, leaseEpoch, taskID, f)
	return ev, wire(err)
}

func (c *Client) RecordCycleFailure(ctx context.Context, req contract.CycleFailureRequest) (contract.CycleFailureResponse, error) {
	esc, id, err := c.e.RecordCycleFailure(ctx, c.host, req.LeaseEpoch, req.TaskID, req.Phase, req.FamilyKey, req.Summary)
	return contract.CycleFailureResponse{Escalated: esc, DecisionID: id}, wire(err)
}

func (c *Client) EscalateExhaustedRetries(ctx context.Context, req contract.EscalationRequest) (string, error) {
	id, err := c.e.EscalateExhaustedRetries(ctx, c.host, req.LeaseEpoch, req.TaskID, req.Attempts, req.Summary)
	return id, wire(err)
}

func (c *Client) CompleteTask(ctx context.Context, leaseEpoch int, taskID string) error {
	return wire(c.e.CompleteTask(ctx, c.host, leaseEpoch, taskID))
}

func (c *Client) CompleteTaskDelivered(ctx context.Context, req contract.CompleteTaskRequest) error {
	return wire(c.e.CompleteTaskWithDelivery(ctx, c.host, req.LeaseEpoch, req.TaskID, req.Delivery))
}

func (c *Client) EscalateBlocked(ctx context.Context, req contract.EscalateBlockedRequest) (string, error) {
	id, err := c.e.EscalateBlocked(ctx, c.host, req)
	return id, wire(err)
}

func (c *Client) RecordSeatUsage(ctx context.Context, req contract.RecordSeatUsageRequest) (contract.RecordSeatUsageResponse, error) {
	resp, err := c.e.RecordSeatUsage(ctx, c.host, req)
	return resp, wire(err)
}

func (c *Client) RecordReviewVerdict(ctx context.Context, req contract.ReviewVerdictRequest) error {
	return wire(c.e.RecordHostReviewVerdict(ctx, c.host, req))
}

func (c *Client) ListReviewVerdicts(ctx context.Context, taskID string, leaseEpoch int, commitSHA string) ([]contract.ReviewRecord, error) {
	r, err := c.e.ListReviewVerdicts(ctx, c.host, taskID, leaseEpoch, commitSHA)
	return r, wire(err)
}

func (c *Client) RecordAssumption(ctx context.Context, in contract.AssumptionInput) (contract.Assumption, error) {
	a, err := c.e.RecordAssumption(ctx, c.host, in)
	return a, wire(err)
}

func (c *Client) OpenHostDecision(ctx context.Context, in contract.HostDecisionInput) (contract.HostDecisionResponse, error) {
	ref, err := c.e.OpenHostDecision(ctx, c.host, in)
	return contract.HostDecisionResponse{DecisionID: ref.DecisionID, Revision: ref.Revision, Status: ref.Status}, wire(err)
}

func (c *Client) OpenHostDecisions(ctx context.Context, in contract.HostDecisionBatch) (contract.HostDecisionBatchResponse, error) {
	out, err := c.e.OpenHostDecisions(ctx, c.host, in)
	return out, wire(err)
}

func (c *Client) EffectiveRouting(ctx context.Context) (contract.RoutingConfig, error) {
	r, err := c.e.EffectiveRouting(ctx)
	return r, wire(err)
}

func (c *Client) EffectivePolicy(ctx context.Context) (contract.PolicyConfig, error) {
	p, err := c.e.EffectivePolicy(ctx)
	return p, wire(err)
}
