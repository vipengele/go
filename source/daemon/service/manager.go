package service

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"time"

	"go.vipengele.org/cli/spec/paths"
)

// Manager controls one service through the service manager of its operating
// system. Every method takes only a context that bounds the call.
type Manager interface {
	// Prepare creates what Install needs, such as the directories and files
	// the driver writes, without registering the service.
	Prepare(ctx context.Context) error
	// Install registers the service with the service manager.
	Install(ctx context.Context) error
	// Uninstall removes the service from the service manager.
	Uninstall(ctx context.Context) error
	// Start asks the service manager to start the service.
	Start(ctx context.Context) error
	// Stop asks the service manager to stop the service.
	Stop(ctx context.Context) error
	// Restart leaves the installed service running: it restarts a running
	// service and starts a stopped one. A service that is not installed
	// fails with an error wrapping ErrNotInstalled.
	Restart(ctx context.Context) error
	// CheckPrivileges fails with an error wrapping ErrPrivilegesRequired when
	// the process lacks the privileges Install, Uninstall, Start, Stop,
	// Restart and Prepare need, and runs nothing else. It returns nil for a user-scope
	// service.
	CheckPrivileges(ctx context.Context) error
	// Status reports the service as the service manager sees it.
	Status(ctx context.Context) (Status, error)
}

// New validates cfg against the rules of the target GOOS and returns the
// Manager of the driver for that GOOS. The target is runtime.GOOS unless
// WithGOOS sets another. The Manager is nil on every error.
//
// The checks run in a fixed order, and the first that fails decides the
// error:
//
//  1. An identity from WithIdentity that fails its Validate returns an error
//     wrapping ErrInvalidConfig.
//  2. A process inside a container returns a *ContainerError, which matches
//     ErrContainer, whatever cfg and the GOOS are. WithContainer decides
//     when set; otherwise paths.InContainerFor decides with the identity,
//     and paths.InContainer without one.
//  3. An invalid cfg, then an invalid Hardening from WithSystemdHardening,
//     then an invalid watchdog from WithSystemdNotify, then an invalid log
//     path from WithLaunchdLogs, returns an error wrapping ErrInvalidConfig.
//  4. On windows, ScopeUser and a WorkingDir return an error wrapping
//     ErrUnsupported that names the scope or the field.
//  5. A GOOS without a driver returns an error wrapping ErrUnsupported. The
//     drivers are systemd on linux, launchd on darwin and the service control
//     manager on windows; every other GOOS has none.
//
// The windows driver reaches the service control manager of the host. On a
// host other than Windows, New with WithGOOS("windows") returns it, and every
// method of the Manager fails with an error wrapping ErrUnsupported.
func New(cfg Config, opts ...Option) (Manager, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	goos := o.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	if o.identity != nil {
		if err := o.identity.Validate(); err != nil {
			return nil, fmt.Errorf("%w: identity: %w", ErrInvalidConfig, err)
		}
	}
	if o.inContainer(goos) {
		return nil, &ContainerError{Instead: containerInstead}
	}
	if err := cfg.validate(goos); err != nil {
		return nil, err
	}
	if o.hardening != nil {
		if err := o.hardening.validate(); err != nil {
			return nil, err
		}
	}
	if err := o.notify.validate(); err != nil {
		return nil, err
	}
	if err := o.launchd.validate(); err != nil {
		return nil, err
	}
	switch goos {
	case "linux":
		h := DefaultHardening(cfg.Scope)
		if o.hardening != nil {
			h = *o.hardening
		}
		return &systemd{
			cfg:        cfg,
			hardening:  h,
			notify:     o.notify,
			selfUpdate: o.selfUpdate,
			run:        execRunner,
			euid:       os.Geteuid(),
			lookupEnv:  os.LookupEnv,
			lingerDir:  "/var/lib/systemd/linger",
		}, nil
	case "darwin":
		return &launchd{
			cfg:       cfg,
			logs:      o.launchd,
			run:       execRunner,
			euid:      os.Geteuid(),
			uid:       os.Getuid(),
			lookupEnv: os.LookupEnv,
			sleep:     sleepContext,
		}, nil
	case "windows":
		if cfg.Scope == ScopeUser {
			return nil, fmt.Errorf("%w: Scope: ScopeUser on %s", ErrUnsupported, goos)
		}
		if cfg.WorkingDir != "" {
			return nil, fmt.Errorf("%w: WorkingDir on %s", ErrUnsupported, goos)
		}
		return &windowsDriver{
			cfg:   cfg,
			scm:   hostSCM(),
			sleep: sleepContext,
		}, nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, goos)
	}
}

// sleepContext waits d and returns nil, or returns ctx's error as soon as ctx
// ends first. The timer is stopped on both paths.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// inContainer reports whether the process runs inside a container on goos:
// the WithContainer seam when set, and otherwise the detection of
// cli/spec/paths, with the <PREFIX>_CONTAINER override when an identity is
// set.
func (o *options) inContainer(goos string) bool {
	if o.container != nil {
		return o.container()
	}
	p := paths.Probes{GOOS: goos, LookupEnv: o.lookupEnv}
	if o.identity != nil {
		return paths.InContainerFor(*o.identity, p)
	}
	return paths.InContainer(p)
}
