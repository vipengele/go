package github_test

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The package github does not depend on github/app, so a package that imports github alone cannot
// reach an App's private key (ADR-0101).
func TestGithubDoesNotDependOnApp(t *testing.T) {
	out, err := exec.CommandContext(t.Context(), "go", "list", "-deps", "go.vipengele.org/github").Output()
	if err != nil {
		var stderr []byte

		var exit *exec.ExitError
		if errors.As(err, &exit) {
			stderr = exit.Stderr
		}

		t.Fatalf("go list: %v\n%s", err, stderr)
	}

	deps := strings.Fields(string(out))

	// Without this, a list that names nothing of the module passes.
	if !slices.Contains(deps, "go.vipengele.org/github/internal/rest") {
		t.Fatalf("go list names no go.vipengele.org/github/internal/rest:\n%s", out)
	}

	if slices.Contains(deps, "go.vipengele.org/github/app") {
		t.Error("go.vipengele.org/github depends on go.vipengele.org/github/app")
	}
}
