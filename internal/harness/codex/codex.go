// Package codex is the local stub adapter for the codex harness.
// It performs zero live CLI or API calls.
package codex

import "github.com/duchoang/wolong/internal/harness"

// ID is the registry key of this driver.
const ID = "codex"

// New returns the stub driver. codex is modeled with a narrower ceiling than
// claude-code: it cannot enforce a per-seat tool allowlist, so a seat whose
// authority relies on one must not be placed on it.
func New() *harness.Stub {
	return harness.NewStub(ID, harness.NewCapabilitySet(
		harness.CapEnforceReadOnly,
		harness.CapEnforceWriteScope,
		harness.CapSessionResume,
	))
}
