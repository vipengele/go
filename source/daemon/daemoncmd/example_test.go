package daemoncmd_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/daemoncmd"
	"go.vipengele.org/daemon/selfupdate"
	"go.vipengele.org/daemon/service"
	"go.vipengele.org/host"
	"go.vipengele.org/update"
)

// selfUpdater is the member of a daemon that updates itself in process. It calls apply once, and
// a daemon passes
//
//	func(ctx context.Context) error { return machine.Apply(ctx, cfg, selection) }
//
// Machine.Apply installs the release, records the update as pending and returns an error wrapping
// daemon.ErrRestartRequired. Returning that error from the member ends host.Host.Run with an
// error for which daemon.RestartRequested is true, so the process exits 0 (a Windows service
// exits with daemon.WindowsRestartExitCode) and its service supervisor starts the installed
// binary. An update that fails any other way is returned as it is and fails the run.
func selfUpdater(apply func(context.Context) error) host.Service {
	return host.NewService("self-updater", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		return apply(ctx)
	})
}

// A daemon that updates itself shares one update.Config and one selfupdate.Machine between the
// update command, the pre-run hooks of the command line and the Host of the daemon.
func Example_selfUpdate() {
	dir, err := os.MkdirTemp("", "selfupdate-example")
	if err != nil {
		fmt.Println("temp dir:", err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// The Machine keeps the record of the update in a file and knows the running version.
	// Its directory is the service's; the update command keeps its own state in another one.
	recordDir := filepath.Join(dir, "service")
	if err := os.Mkdir(recordDir, 0o700); err != nil {
		fmt.Println("service directory:", err)
		return
	}
	machine, err := selfupdate.New(selfupdate.NewFileStore(filepath.Join(recordDir, "update.json")), "v1.0.0")
	if err != nil {
		fmt.Println("machine:", err)
		return
	}

	// One Config, with the Machine as its BackupGuard. It goes to NewUpdate, to Machine.Apply and,
	// through Config.UpdateCheckHooks, to the pre-run hook that removes a stale backup on Windows,
	// which keeps the backup of a pending update only when it holds the guard.
	cfg := update.Config{
		Identity: spec.Identity{
			Name:      "demo",
			Owner:     "vipengele",
			Repo:      "demo",
			EnvPrefix: "DEMO",
			DirName:   "demo",
		},
		// A placeholder for the tool's own minisign public key, which a tool typically embeds from
		// its minisign.pub. This example verifies no release with it.
		TrustedKeys: []string{"RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"},
		Version:     "v1.0.0",
		StateDir:    filepath.Join(dir, "command"),
		BackupGuard: machine,
	}
	if _, _, err := cfg.UpdateCheckHooks(); err != nil {
		fmt.Println("hooks:", err)
		return
	}

	// The update command installs a release, records it with Machine.Begin and restarts the
	// service that runs the installed binary.
	manager := func(context.Context, *spec.Invocation) (service.Manager, error) {
		return nil, service.ErrUnsupported
	}
	cmds := daemoncmd.NewUpdate(daemoncmd.UpdateConfig{
		Update:        cfg,
		Machine:       machine,
		Manager:       manager,
		ServiceBinary: filepath.Join(dir, "demo"),
	})
	fmt.Println("command:", cmds[0].Name)

	// The update guard judges the boot of an updated build before the member starts, rolling the
	// update back when the build is out of attempts, and confirms the update once the Host is
	// ready and every member runs or has completed.
	// The member stands in for the in-process update, which would call Machine.Apply. A program's own
	// Host is made without Secondary, which keeps this one from setting up the test process.
	installed := func(context.Context) error {
		return fmt.Errorf("v1.1.0 installed: %w", daemon.ErrRestartRequired)
	}
	h, err := host.New(host.Secondary())
	if err != nil {
		fmt.Println("host:", err)
		return
	}
	daemon.UseUpdateGuard(h, machine)
	h.Add(selfUpdater(installed))

	err = h.Run(context.Background())
	fmt.Println("restart requested:", daemon.RestartRequested(err))
	// Output:
	// command: update
	// restart requested: true
}
