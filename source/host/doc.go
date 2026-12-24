// Package host is the lifecycle engine of a program: it runs the program's services, tasks,
// companions and groups of them under one root context, one stop order and one grace period
// (ADR-0065).
//
// A service runs until it is told to stop, and stopping by itself is a failure. A task is a
// service marked as one that completes, so finishing cleanly is expected. A companion supports the
// others, as signal handling, a service manager or an instance lock does, and never keeps the
// program running. A group starts its members in order, stops them in reverse and is itself a
// service or a task.
package host
