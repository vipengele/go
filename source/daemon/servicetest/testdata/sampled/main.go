// Command sampled is a minimal daemon on a Host: it reports READY=1 when systemd listens for it, then
// blocks until SIGTERM or SIGINT and exits 0. With the argument "replace-self" it first replaces its
// own binary, by the steps of a self-update, and exits 1 when it cannot.
package main

import (
	"context"
	"fmt"
	"os"

	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "replace-self" {
		if err := replaceSelf(); err != nil {
			fmt.Fprintln(os.Stderr, "sampled: replace-self:", err)
			os.Exit(1)
		}
	}
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "sampled:", err)
		os.Exit(1)
	}
}

// replaceSelf writes a copy of the running binary beside it, moves the binary aside, the copy into
// its place, and removes the old one.
func replaceSelf() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	if err := os.WriteFile(exe+".new", data, 0o755); err != nil {
		return err
	}
	if err := os.Rename(exe, exe+".old"); err != nil {
		return err
	}
	if err := os.Rename(exe+".new", exe); err != nil {
		return err
	}
	return os.Remove(exe + ".old")
}

func run(ctx context.Context) error {
	h, err := host.New()
	if err != nil {
		return err
	}
	host.UseSignals(h)
	daemon.UseSystemd(h)
	h.Add(host.NewService("sampled", func(ctx context.Context, report func(host.Status)) error {
		report(host.Running())
		<-ctx.Done()
		return nil
	}))
	return h.Run(ctx)
}
