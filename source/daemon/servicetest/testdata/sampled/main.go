// Command sampled is a minimal daemon on a Host: it reports READY=1 when systemd listens for it, then
// blocks until SIGTERM or SIGINT and exits 0.
package main

import (
	"context"
	"fmt"
	"os"

	"go.vipengele.org/daemon"
	"go.vipengele.org/host"
)

func main() {
	if err := run(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, "sampled:", err)
		os.Exit(1)
	}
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
