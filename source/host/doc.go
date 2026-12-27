// Package host is the lifecycle engine of a program: it runs the program's services, tasks,
// companions and groups of them with one stop order and one grace period (ADR-0065).
//
// A Service runs until it is told to stop, and stopping by itself is a failure. A Task is a
// Service marked as one that completes, so finishing cleanly is expected. A Companion supports the
// others, as signal handling, a service manager or an instance lock does, and never keeps the
// program running. A Group starts its members in order, stops them in reverse and is itself a
// Service, a Task or a Companion, as its members make it.
//
// # Running
//
// New makes a Host, Add and Configure say what it runs, and Run, called once, runs it:
//
//  1. The configuration step of ConfigureConfiguration loads the configuration, which Config reads.
//  2. The logging step of ConfigureLogging builds the logger, which Logger returns.
//  3. A default Host makes that logger slog's default, unless it writes through that default, and
//     starts the root Execution context.
//  4. The Configure steps run in the order added.
//  5. The members start in Order, each once the one before it is ready, within the start timeout.
//  6. The Host runs until a member fails, one asks for everything to stop with ErrStop, the context
//     is cancelled, or none but companions is left.
//  7. The members stop in the reverse of the start order, all within one grace period, and Run
//     returns the errors joined, what stopped the Host first.
//
// An error of the first four returns from Run with nothing started.
//
// ErrStop, and the context.Canceled of a member that is being stopped, are no failures, themselves
// or wrapped. An error that joins either with any other error is one, whether errors.Join or a
// fmt.Errorf with several %w joined them, so a failed flush or close beside it is reported.
//
// Members run with the values of the context given to Run, under the root and with no Correlation
// ID: a member that serves many operations starts a unit of work for each. The members of a Group
// have its name as their service name.
//
// # Status
//
// A Service built with NewService says how it is doing, and nothing infers it: it reports Running
// once it does its work, and Waiting, with a reason, while something outside the build keeps it from
// that, such as a database that is down (ADR-0099). Its start ends at the first report, so a Service
// that waits holds up neither the members after it nor EventReady. Wait only for what is outside the
// build, and return an error to give up or for what the build itself has wrong: a wait has no limit,
// and one for what never comes lasts as long as the process.
//
// The Host sets the other states: a member is starting until it reports or its Start returns nil,
// which makes one that reports nothing, such as a Task, running, and it ends completed or failed.
// Host.Status returns the latest Status of every member, and an Observer gets each change as an
// EventMemberStatus.
//
// # Default and secondary Hosts
//
// A default Host, the one of main, sets up what a process has one of: slog's default logger and the
// root, which WithServiceName names and WithInitialiser gives its properties. Both stay after Run
// returns, so a process runs one default Host, and Run of another returns execctx.ErrStarted.
//
// A Host made with Secondary has a logger and a configuration of its own and touches neither. Its
// members run under the root when one is started, and otherwise under the Execution context of the
// context given to Run. A test runs a Secondary Host, unless what it tests is the set-up itself: it
// then calls execctxtest.Reset, restores slog's default and does not run in parallel.
//
// # Adding members while running
//
// A Task, such as the handler of a command, may add members to the running Host. They are held and
// started as one batch, in Order, once no Task is running. The batch is dropped when the Host stops
// first, as it does when the Task fails. Adding with no Task running is ErrLateAdd, and a Group
// takes no member once started, which is ErrGroupStarted. Both stop the Host as a failure does.
//
// An Observer is told of all this by Events. EventReady comes once, when every member added has
// started, waiting or not, and no Task is left that could add another.
//
// # Signals
//
// The package registers for no signal unless UseSignals is called. The first SIGINT or SIGTERM then
// stops the Host, and a second makes Run return ErrInterrupted at once. A test sends signals of its
// own through WithSignalSource.
package host
