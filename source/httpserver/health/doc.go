// Package health is a registry of health checks and the HTTP handler that answers the probes and
// the status of a process from it.
//
// A Health, built with New, runs every check it holds, concurrently and each under its own
// timeout, whenever a Snapshot is asked for. A Liveness check says whether the process should be
// restarted, a Readiness check whether it should receive traffic. The snapshot is down when a
// liveness check fails, else unready when a readiness check fails, else ok.
//
//	h := health.New()
//	if err := h.Add("db", pingDB); err != nil {
//		return err
//	}
//	mux.Handle("/", h.Handler())
//
// /status returns each check's raw error text and the update state, so it is not listed as
// unauthenticated: only /livez and /readyz are, and /status stays behind the Authenticator or on a
// loopback or admin listener.
//
// Add registers one check and AddAll several, all or none. SnapshotOf runs only the checks of
// the kinds it is given and never calls the UpdateReporter: a probe never waits on the update
// state, and SnapshotOf(ctx, Liveness) never on a Readiness check.
//
// A check still running when its timeout expires fails with ErrCheckTimeout and is left to return
// on its own; until it does, later snapshots report it as failing without running it again.
//
// A check has one run at a time, shared by the snapshots taken while it runs. A run ends at the
// check's own timeout, never with a caller's context, so a client that drops its probe fails the
// probe of no other client.
//
// WithUpdateReporter gives a Health the self-update state of the process, which a Snapshot carries
// as Update and /status as its "update" object. The reporter is bounded like a check, and one that
// fails, panics or is still running reports UpdateUnknown, never UpdateIdle. It never changes the
// snapshot's status, and /livez and /readyz never call it.
//
// Handler answers /livez, /readyz and /status. The body of /status is the Snapshot inside the
// envelope commons/envelope writes, with "schema" first.
package health
