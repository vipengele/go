package selfupdate_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"go.vipengele.org/cli/spec"
	"go.vipengele.org/cli/spec/paths"
	"go.vipengele.org/daemon"
	"go.vipengele.org/daemon/selfupdate"
	"go.vipengele.org/daemon/service"
	"go.vipengele.org/host"
	"go.vipengele.org/update"
)

// buildVersion stands in for the version of the running build, which a tool reads from
// go.vipengele.org/cli/core/buildinfo.
const buildVersion = "v1.0.0"

// mytool is the identity of the tool, whose EnvPrefix makes MYTOOL_HOME its home root.
func mytool() spec.Identity {
	return spec.Identity{Name: "mytool", Owner: "acme", Repo: "mytool", EnvPrefix: "MYTOOL", DirName: "mytool"}
}

// install installs the system service, as root.
func install(ctx context.Context) error {
	mgr, err := service.New(service.Config{
		Name:        "mytool",
		Description: "My tool",
		// The binary has a directory of its own, since WithSelfUpdate makes all of it writable to the
		// service.
		Binary: "/opt/mytool/mytool",
		Args:   []string{"serve"},
		// systemd sets no HOME for a system service without a User. MYTOOL_HOME is what every directory
		// of the tool is resolved under instead: the state of the update and the instance lock.
		Env: map[string]string{"MYTOOL_HOME": "/var/lib/mytool"},
	},
		service.WithIdentity(mytool()),
		service.WithSystemdNotify(0),
		// The sandbox of the unit then leaves /opt/mytool writable, whatever its hardening makes
		// read-only.
		service.WithSelfUpdate(),
	)
	if err != nil {
		return err
	}
	return mgr.Install(ctx)
}

// serve is what the service runs.
func serve(ctx context.Context) error {
	dirs, err := paths.Resolve(mytool(), paths.Options{}, paths.State)
	if err != nil {
		return err
	}
	// The store creates no directory.
	if err := os.MkdirAll(dirs.State(), 0o700); err != nil {
		return err
	}
	machine, err := selfupdate.New(selfupdate.NewFileStore(filepath.Join(dirs.State(), "selfupdate.json")), buildVersion)
	if err != nil {
		return err
	}
	updates, err := selfupdate.NewService(update.Config{
		Identity: mytool(),
		Version:  buildVersion,
		// A placeholder for the tool's own minisign public key, which a tool embeds from its
		// minisign.pub.
		TrustedKeys: []string{"RWQf6LRCGA9i53mlYecO4IzT51TGPpvWucNSCh1CBM0QTaLn73Y7GFO3"},
		StateDir:    dirs.State(),
	}, machine, selfupdate.DefaultSettings(), func(s selfupdate.Settings) selfupdate.Settings { return s })
	if err != nil {
		return err
	}

	h, err := host.New()
	if err != nil {
		return err
	}
	host.UseSignals(h)
	daemon.UseInstanceLock(h, mytool(), paths.Options{})
	daemon.UseUpdateGuard(h, machine)
	daemon.UseSystemd(h)
	h.Add(updates)

	err = h.Run(ctx)
	if daemon.RestartRequested(err) {
		// The process exits 0 and systemd starts the installed binary.
		return nil
	}
	return err
}

// A system service that updates its own binary under systemd: "mytool install" installs it, and the
// unit runs "mytool serve".
func Example_systemService() {
	run := serve
	if len(os.Args) > 1 && os.Args[1] == "install" {
		run = install
	}
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "mytool:", err)
		os.Exit(1)
	}
}
