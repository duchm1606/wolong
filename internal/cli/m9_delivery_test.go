package cli

import (
	"io"
	"strings"
	"testing"

	"github.com/duchoang/wolong/internal/runner"
)

func parseRunnerFlags(t *testing.T, args ...string) (runnerOptions, error) {
	t.Helper()
	fs := newFlagSet("test", io.Discard)
	var ro runnerOptions
	addRunnerFlags(fs, &ro)
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return ro, ro.validate(fs)
}

// Delivery is opt-in per project: the flags apply to --repo, the file to each project.
func TestDeliveryFlagsAndProjectsFile(t *testing.T) {
	ro, err := parseRunnerFlags(t, "--repo", t.TempDir(), "--verify-cmd", "true", "--base-branch", "main", "--delivery-mode", "rebase-merge")
	if err != nil || ro.deliveryMode != runner.DeliveryRebaseMerge || ro.deliveryHook != "" {
		t.Fatalf("rebase-merge: %+v %v", ro, err)
	}
	ro, err = parseRunnerFlags(t, "--repo", t.TempDir(), "--verify-cmd", "true", "--delivery-mode", "hook", "--delivery-hook", "git push")
	if err != nil || ro.deliveryMode != runner.DeliveryHook || ro.deliveryHook != "git push" {
		t.Fatalf("hook: %+v %v", ro, err)
	}
	if ro, err = parseRunnerFlags(t, "--repo", t.TempDir(), "--verify-cmd", "true"); err != nil || ro.deliveryMode != "" {
		t.Fatalf("delivery is not off by default: %+v %v", ro, err)
	}
	repo := t.TempDir()
	for name, args := range map[string][]string{
		"an unknown mode":               {"--repo", repo, "--verify-cmd", "true", "--delivery-mode", "push"},
		"rebase-merge without a base":   {"--repo", repo, "--verify-cmd", "true", "--delivery-mode", "rebase-merge"},
		"hook without a command":        {"--repo", repo, "--verify-cmd", "true", "--delivery-mode", "hook"},
		"a hook command without a mode": {"--repo", repo, "--verify-cmd", "true", "--delivery-hook", "true"},
		"a hook with rebase-merge":      {"--repo", repo, "--verify-cmd", "true", "--base-branch", "main", "--delivery-mode", "rebase-merge", "--delivery-hook", "true"},
		"delivery without a repository": {"--delivery-mode", "hook", "--delivery-hook", "true"},
	} {
		if _, err := parseRunnerFlags(t, args...); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// with a projects file only, the flags have nothing to apply to
	pf := writeProjectsFile(t, `{"p":{"repoPath":"/r","verifyCmd":"true"}}`)
	if _, err := parseRunnerFlags(t, "--projects-file", pf, "--delivery-mode", "hook", "--delivery-hook", "true"); err == nil || !strings.Contains(err.Error(), "--repo") {
		t.Errorf("delivery flags next to a projects file only: %v", err)
	}

	got, err := loadProjectsFile(writeProjectsFile(t, `{
		"a":{"repoPath":"/r/a","baseBranch":"main","deliveryMode":"rebase-merge"},
		"b":{"repoPath":"/r/b","deliveryMode":"hook","deliveryHook":"./ship.sh"},
		"c":{"repoPath":"/r/c"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if a := got["a"]; a.DeliveryMode != runner.DeliveryRebaseMerge || a.DeliveryHook != "" {
		t.Fatalf("a = %+v", a)
	}
	if b := got["b"]; b.DeliveryMode != runner.DeliveryHook || b.DeliveryHook != "./ship.sh" {
		t.Fatalf("b = %+v", b)
	}
	if c := got["c"]; c.DeliveryMode != "" || c.DeliveryHook != "" {
		t.Fatalf("c = %+v: delivery is off unless a project asks for it", c)
	}
	for name, body := range map[string]string{
		"an unknown mode":             `{"p":{"repoPath":"/r","deliveryMode":"push"}}`,
		"rebase-merge without a base": `{"p":{"repoPath":"/r","deliveryMode":"rebase-merge"}}`,
		"hook without a command":      `{"p":{"repoPath":"/r","deliveryMode":"hook"}}`,
		"a command without hook mode": `{"p":{"repoPath":"/r","deliveryHook":"true"}}`,
	} {
		if _, err := loadProjectsFile(writeProjectsFile(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
