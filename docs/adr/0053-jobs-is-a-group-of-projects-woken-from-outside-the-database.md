# `jobs` is a group of projects, woken from outside the database, and does not adopt River

Status: accepted. It applies ADR-0001 and ADR-0004 (a project is released alone), follows the shape of
`0052-telemetry-is-a-group-of-projects-a-core-and-one-adapter-per-sibling.md`, and uses the `postgres`
project of `0050-postgres-is-a-project-of-its-own-on-pgx-with-pooled-and-direct-endpoints-and-a-forward-migration-runner.md`
for its database.

A **Job service** and **Job worker**s run deferred work on a Neon database that scales to zero (it
suspends after five minutes without a query) and on Cloud Run services that scale to zero.

## The rule

- **Projects.** `source/jobs` is a grouping directory. `jobs/core` holds the model, the `Store` and
  `Waker` seams, the `Authenticator` that signs outgoing and verifies incoming requests, the wire
  contract, an in-memory store and the conformance suite every store runs.
  `jobs/service` is the REST API, claim, lease, retry and schedule logic, embedded by the consumer's
  `main`. `jobs/sdk` is the client that creates jobs and reads them, and the worker that serves a
  **Job worker**'s handlers and runs its own server.
  `jobs/store/postgres` is the store on `postgres`, owning the jobs schema and its migrations.
  `jobs/gcp` is the Cloud Tasks `Waker` and Google ID-token authentication. Every adapter requires
  `core`; `service`, `sdk` and `core` know no Google. The deployment (the `main`, the image, the queue
  and the database) lives in the consumer's repository.
- **A **Job** is ordered **Task**s, the run of a **Job spec**.** A **Job spec** is the immutable,
  anonymous definition of a **Job**: a name, tags a dashboard filters by, an idempotency key and ordered
  **Task spec**s, each naming its own **Namespace**, so one **Job** can run on several **Job worker**s. It
  is written by whatever creates it, a create or a **Schedule**, and never read on its own. A **Job**
  and its **Task**s are the mutable run of a spec, and each claim of a **Task** is an **Attempt**, which
  keeps its lease, its outcome, its error and its last heartbeat. A **Wake-up** delivers one **Task** to
  its **Job worker**; when it succeeds the service makes the next due and registers its **Wake-up**. A **Task**'s run is bounded by
  the delivery deadline of Cloud Tasks (30 minutes), and a **Job** by nothing but its **Task**s.
  A **Task** that succeeds stores a result, which the handler returns, and a later **Task** of the
  **Job** reads it on demand through the SDK, so a delivery never carries earlier results. A result is
  bounded by one limit (256 KiB by default) that the claim announces to the worker. A running **Task**
  is `executing`. Parallel **Task**s and branching are not part of this decision.
- **A **Wake-up** is registered before the commit.** A create or a state change registers the
  **Wake-up** and then makes one atomic write that records its handle and sequence number, fenced on
  the state, attempt and sequence number the service read. No transaction is held open across reads.
  A failed registration writes nothing and the caller is told. A write that fails with a known rollback
  deletes the **Wake-up**, and one that fails with an unknown outcome leaves it and tells the caller the
  outcome is unknown. An orphan **Wake-up** finds nothing and does nothing.
- **A **Wake-up** has no name of ours.** The Waker returns a handle that only a cancel uses. A chosen
  name would make Cloud Tasks refuse a second registration of the same name for a while after the first
  ran or was deleted, which silently drops it. A second delivery is harmless because a claim is
  exclusive and fenced by the attempt.
- **The service owns recovery, with one live **Wake-up** per **Task**.** A **Task** holds the sequence
  number and handle of its one pending **Wake-up**, and a delivery carries the sequence number; a
  delivery whose number is not the current one is acknowledged and does nothing, so duplicates and
  stale deliveries cannot multiply a chain. A claim registers a **Wake-up** at the **Lease** expiry
  (plus a small skew, and no later than the **Waker**'s `MaxAhead` allows) under the next sequence
  number and then claims in one atomic write; a claimer that loses the race cancels its own
  **Wake-up**. A delivery that finds the **Task** leased, not yet due or past its **Lease** makes
  the service register the next **Wake-up** (at the **Lease** expiry, at the due time, or at the
  retry backoff) under the next sequence number before it answers, and the worker answers 2xx only
  when the service says one is registered. A report that finishes a **Task** cancels the pending
  **Wake-up** after its commit, best effort; a survivor finds the **Task** finished and ends. A dead
  worker's **Task** is therefore recovered without relying on Cloud Tasks' retry settings.
- **A delivery carries references, not content.** The request body names the job, the **Task**, the
  sequence number, and the **Task**'s **Namespace** and kind, so a **Job worker** checks both before
  it claims and a misrouted delivery spends no attempt; a claim also states the worker's **Namespace**
  and the service refuses it for another **Task**'s (a firing names the **Schedule**, its generation and the occurrence); the payload and
  the rest come back from the claim, so Cloud Tasks' task size limit never bounds a payload. The
  service builds the target URL (the **Namespace** address, or its own base URL for a firing) and the
  **Waker** only delivers it, so a **Namespace** address that changes later reaches only
  **Wake-up**s registered after the change.
- **A report and a claim are idempotent.** A worker repeats a report within the delivery deadline, and
  the service answers a repeated report of an outcome it already holds with that outcome; a claim
  carries a request identifier so a repeated claim returns the first. A report that never arrives
  leaves the **Task** to lapse, so a **Task** runs at least once and handlers are idempotent; a
  **Task** recorded as succeeded is never claimed again.
- **Not found, and an unreachable service, are retried within the queue's bounds.** A delivery for a
  **Task** that does not exist, an orphan or one that arrived before its commit, and a delivery the
  service could not answer, is answered 5xx and retried by Cloud Tasks. `jobs/gcp` checks at startup
  that the queue's retries are bounded and last at least thirty minutes. A service or database outage
  longer than the retry window consumes that **Wake-up**; the daily reconcile re-registers it.
- **A daily reconcile repairs consumed Wake-ups.** `POST /reconcile`, called once a day by Cloud
  Scheduler, re-registers every non-finished **Task** whose pending **Wake-up** time (`wake_at`) passed
  more than a grace period (one hour by default) ago, and every live **Schedule** whose next
  occurrence did. Re-registering moves `wake_at` forward, so the set shrinks and the request ends.
  Each re-registration is fenced by the sequence number or the generation, so a **Wake-up** that was
  still alive does no harm, and a deleted **Schedule** is never re-registered. It is the one read made
  with nothing due, and a **Task** or a firing can be late by up to a day plus the grace after an outage.
- **Timed out is derived.** A read shows a **Task** with an expired **Lease** as timed out and writes
  nothing, so listing never wakes the database for a sweep.
- **A **Schedule** is a **Wake-up** that fires at the service.** A recurring **Schedule** has a name
  unique across the service, holds a **Job spec**, and holds one pending firing, registered no further
  ahead than the Waker allows; an earlier arrival hops again. Changing its **Task**s makes a new
  **Job spec** and a new generation. Its occurrence is an ordinal index, starting at 1. A firing is
  acted on only when its generation and its occurrence both equal the **Schedule**'s current ones, so
  a duplicate, an orphan of an update whose outcome was unknown, and a firing of an earlier definition
  are acknowledged and do nothing, and a **Job** is unique on its **Schedule**, generation and
  occurrence. A **Job**'s display name is its spec's name followed by `#` and its occurrence. A firing
  that is acted on makes the **Job** of that occurrence, computes the next occurrence after
  the later of now and this one, and registers the next firing and the **Job**'s first **Wake-up**
  before the commit, cancelling what it registered when anything fails. Occurrences missed during an
  outage are not made up, and occurrences closer than five minutes are refused, since a shorter
  period would keep the database awake. A **Schedule** has an overlap policy: `skip`, the default,
  makes no **Job** for an occurrence while a **Job** of the **Schedule** is unfinished and younger
  than its overlap limit (24 hours by default, so a stuck **Job** cannot block it forever), and
  counts the skip; `allow` lets occurrences overlap. A deleted **Schedule** keeps its row, marked
  deleted, so a generation is never reused.
- **One truth.** The jobs table is the only record; Cloud Tasks holds timers, not state. There is no
  second store of scheduled jobs.
- **Heartbeats are explicit.** A handler extends its **Lease** by calling the SDK; one that does not
  has its context cancelled when the **Lease** ends, so a **Task**'s timeout bounds a handler that has
  stopped responding, and a **Task** is bounded in all by the delivery deadline of Cloud Tasks. No
  keep-alive runs on the handler's behalf, since it would keep a stalled handler's **Lease** alive. A
  heartbeat may carry a small payload, bounded by its own limit, that replaces the previous one, and an
  empty one clears it; the claim of a retry carries the previous **Attempt**'s last heartbeat, so a
  handler can resume where it stopped.
- **Identity.** A **Job** has a unique identifier the service assigns. Its **Job spec** has a name,
  which is for display and unique nowhere, and an idempotency key: the caller's, or a generated unique
  one when none is given, unique across the service. A create with an existing key is a conflict that
  carries the identifier of the **Job** made with that spec, so a caller whose response was lost
  recovers it; the SDK returns it as a typed error. The caller's business
  commit and the create remain two writes; the SDK documents creating the job first, committing the
  business data second, with a handler that does nothing when its data is absent.

## Considered options

- **River, OSS or Pro.** A running River client polls the database every second and its leader loops
  cannot be switched off, so the database never suspends. Pro adds durable periodic jobs, through a
  paid private module that a public library cannot require, and no relief from the polling. River is
  MPL-2.0, which the licence allowlist rejects, and its `river_*` tables would sit beside the `vpg`
  ledger.
- **A Cloud Scheduler tick that drains due jobs.** A tick under five minutes keeps the database awake,
  and a longer one makes every timer late by up to the interval. The daily reconcile is neither this
  nor a sweep on reads: it drains nothing, only re-registers **Wake-up**s an outage consumed.
- **A second store of scheduled jobs (D1, Firestore).** It cannot see a job whose own write was lost, so
  it moves the registration gap instead of closing it, and adds a vendor and a third place to reconcile.
- **Registering the **Wake-up** after the commit.** A crash between the two loses the job silently.
- **Deterministic task names for deduplication.** See above.
- **Relying on Cloud Tasks' redelivery for leased and not-yet-due claims.** Correctness would depend on
  queue settings that no project here owns.
- **The **Job service** calling the worker and holding the request.** Both services are billed for the
  whole run.
- **The worker acknowledging and reporting later.** On request-billed Cloud Run it has no CPU after it
  answers, so it needs always-allocated CPU.
- **An enqueue in the caller's own transaction.** It would tie the **Job service** to the producer's
  database; the **Job service** owns a database of its own.
- **One **Task** per **Job**.** It caps a job at the delivery deadline and leaves no step to resume from.
- **A **Job** that holds its own definition.** A **Schedule** would copy its **Task**s into every **Job**
  it makes, a re-run would have nowhere to start from, and a duplicate firing could not be stopped by
  one key.
- **A create with an existing key returning the existing **Job**.** It hides a conflict between two
  callers that chose the same key for different work; the conflict carries the identifier instead.
- **A keep-alive in the SDK.** It extends the **Lease** of a handler that has stopped responding, which
  is the case the **Lease** exists to bound.
- **A **Namespace** on the **Job**.** It ties every **Task** of a **Job** to one worker.

## Consequences

- **Five projects need their entries.** Each has a component in `.lydite/components.yml`, a `gomod`
  entry in `.gt-repo.yaml` followed by `gt repo sync`, a `use` line in `go.work` and an entry in
  vipengele/go-vanity's registry, merged after its `go.mod` is on `main` (ADR-0047).
- **The Feature's first criterion changes** from a job enqueued in a transaction to a job created
  through the **Job service**, run at least once, and its second criterion says nothing reads the
  database while no **Task** is due or running, apart from the daily reconcile.
- **`jobs/store/postgres` releases after `postgres`.** `postgres` has no release yet, and
  `jobs/store/postgres` requires it; `core`, `sdk` and `service` do not.
- **The outage window is bounded by the reconcile.** See "A daily reconcile" above.
- **An example project runs the whole system as tests.** `examples/jobs` requires `core`, `sdk` and
  `service` at their released tags, so it follows their release.
- **gRPC, authorisation, the admin API and parallel **Task**s** are not part of this decision. Until
  authorisation exists, any authenticated caller may act on any **Namespace**.
