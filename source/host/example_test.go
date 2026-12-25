package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"

	"go.vipengele.org/host"
)

// idle is the work of a service with nothing to do but wait to be stopped.
func idle(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// The steps build the program and Run runs it. The command line is a Task: a handler that serves
// adds its services to the Host, which starts them once the handler has returned. A main leaves out
// Secondary, which keeps the examples of one test binary from sharing a root.
func Example() {
	h, err := host.New(host.Secondary())
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	host.UseSignals(h)
	h.Configure(func(h *host.Host) error {
		h.Add(host.NewTask("command line", func(context.Context) error {
			fmt.Println("handling the command")
			h.Add(host.NewService("server", func(context.Context) error {
				fmt.Println("serving")
				return host.ErrStop // stands in for a signal
			}))
			return nil
		}))
		return nil
	})

	err = h.Run(context.Background())
	if errors.Is(err, host.ErrInterrupted) {
		os.Exit(130)
	}
	if err != nil {
		fmt.Println("run:", err)
		return
	}
	fmt.Println("stopped")
	// Output:
	// handling the command
	// serving
	// stopped
}

// A Group is one member of the Host. This one holds a service, so it runs until something stops the
// Host: here the task, which asks for it with ErrStop.
func ExampleNewGroup() {
	worker := host.NewGroup("worker",
		host.NewService("poller", idle),
		host.NewTask("import", func(context.Context) error {
			fmt.Println("imported")
			return host.ErrStop
		}),
	)

	h, err := host.New(host.Secondary())
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	h.Add(worker)
	fmt.Println(h.Run(context.Background()))
	// Output:
	// imported
	// <nil>
}
