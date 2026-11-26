package proc

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// DeniedFlag returns the first argument in args that is (or is `--flag=value`
// of) one of the denied flags, or "". Live drivers use it to keep operator
// supplied extra arguments from overriding the authority flags the driver
// itself derives from a seat's Authority.
func DeniedFlag(args []string, denied ...string) string {
	for _, a := range args {
		name := a
		if strings.HasPrefix(a, "--") {
			name, _, _ = strings.Cut(a, "=")
		}
		for _, d := range denied {
			if name == d {
				return name
			}
		}
	}
	return ""
}

// ValidFlagValue rejects an empty value or one that a command line parser could
// mistake for another flag.
func ValidFlagValue(what, v string) error {
	switch {
	case v == "":
		return fmt.Errorf("%s must not be empty", what)
	case strings.HasPrefix(v, "-"):
		return fmt.Errorf("%s %q must not start with '-'", what, v)
	case strings.ContainsAny(v, "\x00\r\n"):
		return fmt.Errorf("%s must not contain control characters", what)
	}
	return nil
}

// ResolveWorkdir returns the symlink-resolved absolute form of dir, which must
// be an existing directory.
func ResolveWorkdir(dir string) (string, error) {
	if dir == "" {
		return "", errors.New("workdir is required")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", fmt.Errorf("workdir: %w", err)
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("workdir %q is not a directory", dir)
	}
	return real, nil
}

// ResolveInside resolves p (relative paths are taken relative to root) to an
// existing directory, symlinks followed, that must lie inside root (which must
// already be resolved). It is how a write scope is kept inside the workdir.
func ResolveInside(root, p string) (string, error) {
	if p == "" {
		return "", errors.New("empty path")
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(root, p)
	}
	real, err := filepath.EvalSymlinks(filepath.Clean(p))
	if err != nil {
		return "", fmt.Errorf("%q: %w", p, err)
	}
	rel, err := filepath.Rel(root, real)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%q is outside the workdir", p)
	}
	fi, err := os.Stat(real)
	if err != nil || !fi.IsDir() {
		return "", fmt.Errorf("%q is not a directory", p)
	}
	return real, nil
}
