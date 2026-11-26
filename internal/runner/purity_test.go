package runner

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// vendorWords are harness and connector vendor names that must never appear in
// the runner's non-test sources: a driver is an opaque registry key here.
var vendorWords = []string{"claude", "codex", "deepseek", "anthropic", "openai", "jira", "slack", "github", "gitlab", "telegram", "linear", "atlassian", "beads", "devin"}

const modulePath = "github.com/duchoang/wolong"

// concreteAdapters are the imports the runner must never have.
var concreteAdapters = []string{modulePath + "/internal/harness/claude", modulePath + "/internal/harness/codex", modulePath + "/internal/harness/devin"}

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

// The scanner must detect what it claims to, or a clean scan proves nothing.
func TestPurityScannerDetectsViolations(t *testing.T) {
	for _, bad := range []string{`if driver == "claude-code" {`, `// route to Codex`, `case "devin":`, `"github.com/x/y"`, `"slack"`} {
		if len(scanForbidden(bad)) == 0 {
			t.Fatalf("scanner missed %q", bad)
		}
	}
	if len(scanForbidden(`import "github.com/duchoang/wolong/internal/harness"`)) != 0 {
		t.Fatal("the module path is not a vendor")
	}
}

// The runner is harness-agnostic: no vendor or harness name in its non-test
// sources, and no import of a concrete harness adapter anywhere in the package
// (tests included).
func TestRunnerHasNoVendorOrHarnessNames(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil || len(files) == 0 {
		t.Fatal("no runner sources found", err)
	}
	checked := 0
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, raw, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			for _, bad := range concreteAdapters {
				if path == bad {
					t.Errorf("%s imports the concrete adapter %s", f, bad)
				}
			}
		}
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		checked++
		if hits := scanForbidden(string(raw)); len(hits) > 0 {
			t.Errorf("%s names a vendor or harness: %v", f, hits)
		}
	}
	if checked == 0 {
		t.Fatal("no non-test runner source was checked")
	}
}
