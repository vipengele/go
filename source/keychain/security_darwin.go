//go:build darwin

package keychain

import (
	"context"
	"errors"
	"os/exec"
	"strings"
)

func platformRun() runFunc { return runSecurity }

// runSecurity is the runFunc of macOS. It drops what security writes to standard error, which can
// quote a command it was given.
func runSecurity(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "/usr/bin/security", args...)
	cmd.Stdin = strings.NewReader(stdin)

	var stdout strings.Builder
	cmd.Stdout = &stdout

	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}

	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return "", exitError(exit.ExitCode())
	}

	return "", err
}
