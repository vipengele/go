package servicetest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.vipengele.org/daemon/service"
	"go.vipengele.org/daemon/servicetest/internal/wire"
)

// TestSupervisor proves the sample daemon under systemd in a podman container,
// as a system service, a user service, a system service of Type=notify and a
// system service that replaces its own binary under /usr, which the default
// hardening makes read-only but for service.WithSelfUpdate. It runs only with
// SERVICETEST=1. The driver is built once and shared by every target, so the
// runs do not each rebuild it.
func TestSupervisor(t *testing.T) {
	SkipUnlessEnabled(t)

	binary := filepath.Join(t.TempDir(), "sampled")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./testdata/sampled") // #nosec G204 -- the program is the constant go; its arguments are the constant build verb and package and an output path under the test's temporary directory; no shell is involved
	build.Env = append(build.Environ(), "GOOS=linux", "GOARCH="+runtime.GOARCH, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building testdata/sampled: %v\n%s", err, out)
	}
	driver := filepath.Join(t.TempDir(), "servicetest-driver")
	if out, err := goBuildDriver(t.Context(), driver); err != nil {
		t.Fatalf("building the driver: %v\n%s", err, out)
	}

	targets := []struct {
		name   string
		target Target
	}{
		{"system", Target{Config: config("sampled", service.ScopeSystem)}},
		{"user", Target{Config: config("sampled", service.ScopeUser)}},
		{"system_notify", Target{
			Config: config("sampled-notify", service.ScopeSystem),
			Notify: &Notify{},
		}},
		{"system_self_update", Target{Config: selfReplacingConfig(), SelfUpdate: true}},
	}
	for _, tc := range targets {
		t.Run(tc.name, func(t *testing.T) {
			tc.target.Binary = binary
			tc.target.Driver = driver
			Run(t, tc.target)
		})
	}

	t.Run("system_self_update_without_the_option", func(t *testing.T) {
		target := Target{Binary: binary, Driver: driver, Config: selfReplacingConfig()}
		runScope(t, newHarness(t, os.LookupEnv), service.ScopeSystem, "", func(t *testing.T, c *container) {
			s := newSuite(c, target)
			ctx, cancel := context.WithTimeout(t.Context(), setupTimeout)
			defer cancel()
			if err := s.place(ctx, driver); err != nil {
				t.Fatal(err)
			}
			s.step(t, scenario{"refused", s.readOnlyBinary})
		})
	})
}

// readOnlyBinary installs the service and waits until it reports StateFailed
// because the directory of its binary is read-only.
func (s *suite) readOnlyBinary(ctx context.Context) error {
	if _, err := s.call(ctx, wire.OpInstall, s.target.Config); err != nil {
		return err
	}
	_, err := s.await(ctx, "did not report failed while it cannot replace its binary", func(st service.Status) bool {
		return st.State == service.StateFailed
	})
	if err != nil {
		return err
	}
	if out := s.c.diagnostics(ctx, s.unit, s.user); !strings.Contains(out, "read-only file system") {
		return fmt.Errorf("the journal of %s names no read-only file system:\n%s", s.unit, out)
	}
	return nil
}

// selfReplacingConfig is the sample daemon replacing its own binary, in a
// directory of its own under /usr.
func selfReplacingConfig() service.Config {
	cfg := config("sampled-update", service.ScopeSystem)
	cfg.Binary = "/usr/local/lib/sampled/sampled"
	cfg.Args = []string{"replace-self"}
	return cfg
}

// config is the sample daemon installed under name in scope.
func config(name string, scope service.Scope) service.Config {
	return service.Config{
		Name:        name,
		Description: "servicetest sample daemon",
		Binary:      "/usr/local/bin/sampled",
		Scope:       scope,
	}
}
