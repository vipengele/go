package host_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"go.vipengele.org/host"
)

// idle is the work of a service with nothing to prepare, and nothing to do but wait to be stopped.
func idle(ctx context.Context, report func(host.Status)) error {
	report(host.Running())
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
			h.Add(host.NewService("server", func(_ context.Context, report func(host.Status)) error {
				report(host.Running())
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

// A service that needs something outside the build, here a database, reports Waiting while that is
// down, and the members after it start meanwhile. It returns an error for what is wrong with the
// build itself, or to give up.
func ExampleNewService() {
	pings := []error{errors.New("connection refused"), nil} // stands in for the database
	h, err := host.New(host.Secondary(), host.WithObserver(statusPrinter{}))
	if err != nil {
		fmt.Println("new:", err)
		return
	}
	h.Add(host.NewService("worker", func(ctx context.Context, report func(host.Status)) error {
		for _, down := range pings {
			if down == nil {
				break
			}
			report(host.Waiting("the database is down"))
			select {
			case <-time.After(time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		report(host.Running())
		return host.ErrStop // stands in for the work
	}))
	fmt.Println(h.Run(context.Background()))
	// Output:
	// worker waiting: the database is down
	// worker running
	// worker completed
	// <nil>
}

// statusPrinter is an Observer that prints each change of a Status.
type statusPrinter struct{}

func (statusPrinter) Observe(_ context.Context, e host.Event) {
	if e.Kind == host.EventMemberStatus {
		fmt.Println(e.Member, e.Status)
	}
}
