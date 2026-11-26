package core_test

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vendorWords are connector vendors and harness names that must never appear
// in Core's non-test sources: connectorType and driver IDs are opaque there.
var vendorWords = []string{"claude", "codex", "deepseek", "anthropic", "openai", "jira", "slack", "github", "gitlab", "telegram", "linear", "atlassian", "beads", "devin"}

// modulePath is this repository's own import path; it is not a vendor reference.
const modulePath = "github.com/duchoang/wolong"

func scanForbidden(src string) []string {
	low := strings.ToLower(strings.ReplaceAll(src, modulePath, ""))
	var hits []string
	for _, w := range vendorWords {
		if strings.Contains(low, w) {
			hits = append(hits, w)
		}
	}
	return hits
}

// The scanner must actually detect what it claims to: otherwise a clean scan proves nothing.
func TestPurityScannerDetectsViolations(t *testing.T) {
	for _, bad := range []string{`if driver == "claude-code" {`, `switch c.Type { case "Slack": }`, `// route to GitHub`, `if ct == "telegram"`, `import ".../harness/codex"`} {
		if len(scanForbidden(bad)) == 0 {
			t.Fatalf("scanner missed %q", bad)
		}
	}
	if len(scanForbidden(`import "github.com/duchoang/wolong/internal/store"`)) != 0 {
		t.Fatal("module path must not count as a vendor")
	}
	if len(scanForbidden(`import "github.com/someoneelse/x"`)) == 0 {
		t.Fatal("other github imports must still be flagged")
	}
	if len(scanForbidden(`case "beads":`)) == 0 {
		t.Fatal("scanner missed beads")
	}
	if len(scanForbidden(`conn.Type, conn.Tenant, driverID`)) != 0 {
		t.Fatal("scanner false positive")
	}
}

// Acceptance 10 (purity): zero vendor/harness branching in internal/core.
func TestCoreHasNoVendorOrHarnessNames(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no core sources found", err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		checked++
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if hits := scanForbidden(string(b)); len(hits) > 0 {
			t.Errorf("%s mentions %v", f, hits)
		}
		// Core may import the harness abstraction, never a concrete adapter.
		af, err := parser.ParseFile(token.NewFileSet(), f, b, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range af.Imports {
			p := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(p, "/internal/harness/") {
				t.Errorf("%s imports concrete adapter %s", f, p)
			}
		}
	}
	if checked < 5 {
		t.Fatalf("only %d core sources scanned", checked)
	}
}
