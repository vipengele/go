// Package core is the model and the seams of the jobs service, which runs deferred work on workers
// and a database that scale to zero.
//
// # Model
//
// A Job is ordered Tasks, the run of a Job spec. A Job spec is the immutable, anonymous definition
// of a Job: a name, tags, an idempotency key and ordered Task specs, each naming the Namespace of
// the Job worker that runs it. A Job and its Tasks are the mutable run of a spec, and each claim
// of a Task is an Attempt, which keeps its Lease, its outcome, its error and its last heartbeat.
// A Schedule holds a Job spec and creates a Job at each occurrence.
//
// # Seams
//
// A Store holds the Jobs, Tasks, Attempts and Schedules, and claims a Task in one atomic write
// fenced on the state, the attempt and the sequence number it read. A Waker registers a Wake-up,
// the delivery that tells a Job worker or the service to look at a Task or a Schedule, and cancels
// it by the handle it returned. An Authenticator signs the requests a caller sends and verifies the
// requests it receives. Each seam is an interface, so an adapter in another project implements it
// and this package knows no cloud, no database driver and no HTTP server.
//
// A delivery carries references, not content: the Job, the Task, the sequence number, and the
// Namespace and kind of the Task. The payload and the rest come back from the claim.
package core
