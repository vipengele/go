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
//  1. The Configure steps run in the order added. An error returns from Run with nothing started.
//  2. The members start in Order, each once the one before it is ready, within the start timeout.
//  3. The Host runs until a member fails, one asks for everything to stop with ErrStop, the context
//     is cancelled, or none but companions is left.
//  4. The members stop in the reverse of the start order, all within one grace period, and Run
//     returns the errors joined, what stopped the Host first.
//
// Members run with the values of the context given to Run.
//
// # Adding members while running
//
// A Task, such as the handler of a command, may add members to the running Host. They are held and
// started as one batch, in Order, once no Task is running. The batch is dropped when the Host stops
// first, as it does when the Task fails. Adding with no Task running is ErrLateAdd, and a Group
// takes no member once started, which is ErrGroupStarted. Both stop the Host as a failure does.
//
// An Observer is told of all this by Events. EventReady comes once, when every member added has
// started and no Task is left that could add another.
//
// # Signals
//
// The package registers for no signal unless UseSignals is called. The first SIGINT or SIGTERM then
// stops the Host, and a second makes Run return ErrInterrupted at once. A test sends signals of its
// own through WithSignalSource.
package host
