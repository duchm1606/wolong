// Package claude is the local stub adapter for the claude-code harness.
// It performs zero live CLI or API calls.
package claude

import "github.com/duchoang/wolong/internal/harness"

// ID is the registry key of this driver.
const ID = "claude-code"

// New returns the stub driver. claude-code is modeled as able to enforce
// every capability Core knows about.
func New() *harness.Stub {
	return harness.NewStub(ID, harness.NewCapabilitySet(
		harness.CapEnforceReadOnly,
		harness.CapEnforceWriteScope,
		harness.CapEnforceToolAllowlist,
		harness.CapSessionResume,
	))
}
