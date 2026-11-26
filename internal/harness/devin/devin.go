// Package devin is the Devin harness adapter. Devin is driven over the Agent
// Client Protocol (ACP): JSON-RPC 2.0, one JSON object per line, over the
// stdin/stdout of a `devin acp` child process.
//
// New returns the isolated stub (no process). NewLive returns the opt-in live
// driver; nothing starts a process unless a caller registers it.
package devin

import "github.com/duchoang/wolong/internal/harness"

// ID is the registry key of this driver.
const ID = "devin"

// New returns the stub driver. Devin is modeled with the narrowest ceiling of
// the three adapters: ACP has no path-scoped write or per-tool allowlist
// control, so only a read-only seat (an ACP session mode) can be enforced.
func New() *harness.Stub {
	return harness.NewStub(ID, harness.NewCapabilitySet(harness.CapEnforceReadOnly))
}
