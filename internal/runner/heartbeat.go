package runner

import (
	"context"
	"fmt"
	"sort"

	"github.com/duchoang/wolong/internal/contract"
)

// frozenNotReported is the heartbeat refusal that tells a host Core froze one of
// its tasks for want of a lease report, and at which epoch (see HostHeartbeat).
const frozenNotReported = "frozen_lease_not_reported"

// HeldLeases are the write leases this runner knows it holds: what its
// heartbeat reports, so Core can tell a host that lost its tasks from one that
// merely lost its connection.
func (r *Runner) HeldLeases() []contract.HeldLease {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]contract.HeldLease, 0, len(r.held))
	for id, epoch := range r.held {
		out = append(out, contract.HeldLease{TaskID: id, LeaseEpoch: epoch})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].TaskID < out[j].TaskID })
	return out
}

// advertisement is what this host tells Core it can run: the driver ids of its
// registry and what each can mechanically enforce. A host's abilities are what
// it reports about itself; Core never copies them from anywhere else.
func (r *Runner) advertisement() (harnesses []string, caps map[string][]string) {
	harnesses = r.cfg.Registry.IDs()
	caps = make(map[string][]string, len(harnesses))
	for _, id := range harnesses {
		list := []string{}
		if cs, err := r.cfg.Registry.Capabilities(id); err == nil {
			for _, c := range cs.List() {
				list = append(list, string(c))
			}
		}
		caps[id] = list
	}
	return harnesses, caps
}

// Beat sends one heartbeat and acts on the answer: a lease Core says it has moved
// past is dropped, a task Core froze for want of a report is claimed again at the
// epoch Core names, and every stop Core asks for is carried out (the seats of the
// task killed and verified dead) before it is confirmed. A stop can take a while:
// it runs in the background so the next beat is not late.
//
// A host Core declared dead gets an error: it must not run anything until an
// operator replaces it.
func (r *Runner) Beat(ctx context.Context) error {
	harnesses, caps := r.advertisement()
	ack, err := r.cfg.Core.Heartbeat(ctx, contract.HostHeartbeat{Harnesses: harnesses, Capabilities: caps, HeldLeases: r.HeldLeases()})
	if err != nil {
		return err
	}
	if !ack.Accepted {
		return fmt.Errorf("host %s was declared dead: its heartbeat is refused until it is replaced", r.cfg.HostID)
	}
	r.mu.Lock()
	for _, f := range ack.Fenced {
		switch {
		case f.Reason == frozenNotReported && f.CurrentEpoch > 0:
			// Core froze a task homed here because this process never reported its
			// lease (it restarted). This host is the task's home: report it again.
			r.held[f.TaskID] = f.CurrentEpoch
		case r.held[f.TaskID] == f.HeldEpoch:
			delete(r.held, f.TaskID)
		}
	}
	r.mu.Unlock()
	for _, f := range ack.Fenced {
		if f.Reason != frozenNotReported {
			r.logf("heartbeat: lease of task %s at epoch %d is void (%s; ledger epoch %d)", f.TaskID, f.HeldEpoch, f.Reason, f.CurrentEpoch)
		}
	}
	for _, l := range ack.StopRequested {
		r.stopInBackground(l)
	}
	return nil
}

// stopInBackground carries out Core's request to stop a task, once at a time per task.
func (r *Runner) stopInBackground(l contract.HeldLease) {
	r.mu.Lock()
	if r.stopping[l.TaskID] || r.life.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.stopping[l.TaskID] = true
	r.wg.Add(1)
	r.mu.Unlock()
	go func() {
		defer r.wg.Done()
		defer func() {
			r.mu.Lock()
			delete(r.stopping, l.TaskID)
			r.mu.Unlock()
		}()
		err := r.StopTask(r.life, l.TaskID, l.LeaseEpoch)
		if ce := coreErr(err); ce != nil && ce.Kind == contract.ErrConflict {
			return // the task moved on since the heartbeat; the next beat sees the new state
		}
		if err != nil && r.life.Err() == nil {
			r.logf("stop of task %s at epoch %d: %v", l.TaskID, l.LeaseEpoch, err)
		}
	}()
}
