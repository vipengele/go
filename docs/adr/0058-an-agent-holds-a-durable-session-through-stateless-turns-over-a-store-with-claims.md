# An agent holds a durable session through stateless turns over a store with claims

Status: accepted. It builds on ADR-0055 and ADR-0057
(`0057-every-ai-capability-is-a-group-with-a-core-and-query-is-the-typed-one-shot-layer.md`): the
loop around a **Tool set** was the caller's, and `ai/agent/core` is that loop for a conversation
that lasts days across many inputs, such as one held on a messaging channel. It follows ADR-0050
(`0050-postgres-is-a-project-of-its-own-on-pgx-with-pooled-and-direct-endpoints-and-a-forward-migration-runner.md`)
for the Postgres project. `0062-what-every-ai-seam-shares-lives-in-ai-core.md` supersedes the
statement that `conversational/core` owns the stored form of a **Message**, which is `ai/core`'s.
The code follows this record: no project requires `ai/core`.

An **Agent** holds no state. Everything that persists is in a **Session**, an append-only log, and the unit
of work is a **Turn**: one **Input** in, **Round**s of model and tool calls until the **Model** stops, the
outgoing **Message**s out, and the application's **Acknowledgement** of them. Nothing lives in memory
between Turns, so a process may restart at any point and a second process may serve the next **Input**.

## The rule

- **The Agent is the only door to the Store.** An application hands a **Store** to the Agent when it builds
  it and never calls one. Everything an application does goes through the Agent: `Turn`, `Compact`,
  `Acknowledge`, `Delete`, and the queries for the sessions with pending inputs, the sessions idle since a
  time and the Turns whose acknowledgement is overdue.
- **The Agent depends on `conversational/core` only.** The **Model**, **Tool set**, **Store**, clock and
  summarizer are injected. It does not depend on `jobs` or on any scheduler: `Turn` is a function the caller
  runs from a webhook handler, a queue or a timer, and it is idempotent by the provider's message id.
- **A Session is an append-only log, and its entries are never edited.** Each entry has a monotonic sequence
  number. **Message**s, **Compaction** entries, **Acknowledgement**s and the record of each Turn are entries.
  A Turn's record holds the prompt version hash, the tool set version, the model id and settings, the tool
  calls and the **Usage**, cache reads and writes included. The hashes and the model description come from
  `conversational/core`, one function each, shared with the evals. The stored form of a **Message** is a
  versioned JSON encoding owned by `conversational/core`. It round-trips exactly, opaque reasoning data
  included, because a cache hit needs a byte-identical prefix; the cacheable marks are not stored, because
  the Agent derives them when it builds a **Request**.
- **The Store is one concrete interface, with the behaviour of each operation fixed.** How an
  implementation holds claims, entries or caches is its own; a conformance suite in a `storetest` package of
  `agent/core` checks behaviour only.
  - **Admit(session, input, policy, lease)** is atomic. It appends the **Input**'s **Message** to the log, so
    an **Input** is never lost, and it never starts a second Turn for a message id it has. A free session is
    claimed and a fence returned. A busy session answers by the **Busy policy**: `Reject` returns a typed busy
    error and records nothing; `Enqueue` stores the **Input** in the session's inbox and returns `Queued`;
    `Interrupt` marks the running **Claim** as interrupted, with this **Input** at the front of the inbox.
  - **Renew(fence, lease)** extends the **Claim** and reports an interruption. A stale fence is an error,
    which is how a running Turn learns it was taken over.
  - **Commit(fence, entries)** appends the entries of one **Round**, a tool use and its results together,
    and is refused on a stale fence. The Turn's final commit stores its outgoing **Message**s, which have ids,
    and moves the Turn to awaiting acknowledgement.
  - **Acknowledge(turn, outcome)** appends the **Acknowledgement**, needs no **Claim**, is accepted late and
    ends the delivery phase.
  - **Abort(fence)** releases a **Claim** without committing.
  - **Load(session, after sequence)** and **Delete(session)**, which revokes a live **Claim** and removes
    the entries and the message-id records of the session, so a redelivery starts a new one, with the queries
    above complete the interface.
- **Delivery is part of the Turn.** A Turn is running, then awaiting acknowledgement from its final commit
  until `Acknowledge` or the end of a delivery lease, a setting with a short default. The session is not free
  meanwhile, and a new **Input** follows its **Busy policy**. A **Request** built over a Turn that is not
  acknowledged, which happens after an interrupt or when the lease expired, tells the **Model** that delivery
  was not confirmed; one built over a failed or partial **Acknowledgement** says so, and says what reached the
  user. A delivered Turn renders nothing, which keeps the prompt prefix stable. An **Input** carries the time
  its sender wrote it; written before the previous Turn was acknowledged, it is rendered with a note that its
  sender had not seen the reply. The notes are plain strings the Agent's configuration may replace.
- **The Busy policy is part of the Input,** with a required default on the Agent. It is decided by what
  arrived, not by the session: a user's message may interrupt, a timer's nudge must not.
- **An interrupt is cooperative.** The running Turn learns of it at its next `Renew` or `Commit`, cancels
  the model call in flight and drops its unfinished output, lets a tool already running finish, commits that
  **Round** under its own fence and hands the **Claim** to the front of the inbox. The assistant text it
  produced and never returned is recorded as not sent. The log keeps its order, and the tool uses it completed
  keep their results. A Turn that stops renewing is taken over at the end of its lease, and then the record of
  a tool in flight is lost.
- **A Turn drains its inbox.** At its final commit, a Turn that finds a queued **Input** keeps the **Claim**
  for it and the same `Turn` call runs it, returning the outgoing **Message**s of each **Input** apart. A
  sweeper over the sessions with pending inputs covers a process that died.
- **Tool handlers run at least once.** A Turn resumed after its **Claim** expired continues from the last
  committed **Round**, and the **Model** may repeat a call under a new id, so a handler must tolerate a repeat.
  A **Tool** is cancelled through its context.
- **A repeated message id is answered from the log.** A Turn that completed returns its stored outgoing
  **Message**s, so the caller can send them again; one that is running is in progress whatever the policy;
  one whose **Claim** expired resumes; one that was interrupted is superseded, its **Message** already in the
  log.
- **The Turn renews its own Claim,** at a third of the lease, while the model streams and while tools run.
- **Compaction is an entry, never a rewrite.** The **Compactor** keeps the most recent **Turn**s verbatim,
  clears the results of tool calls older than the last few, and has the rest summarized. It records the
  summary **Message**, the **Turn** it covers up to and the point where tool results are cleared, so the
  **Request** of every **Round** is the same bytes until the next compaction. The Store contract owns the
  entry kind. Past a soft threshold of input tokens, counted from the last **Round**'s **Usage**, a Turn
  reports that compaction is due and the caller runs `Compact`, an **Input** of its own kind under the `Reject`
  policy; past a hard threshold the Agent compacts before the first **Round**; never in the middle of a Turn.
- **Prompt caching is the Agent's, storage caching is not.** The Agent marks the system prompt, the tools and
  the end of the stable prefix when it builds the **Request**, because the Anthropic adapter ignores a
  conversation mark unless they are marked. Retention is a setting of the **Model**, chosen by the
  application. A cache of the Store is the application's, composed around the one it gives the Agent.
- **A channel is the application's.** Webhook verification, delivery windows and templates stay outside.
- **The Store keeps content as received.** Redaction of what is logged or exported is `commons/redaction`
  (ADR-0054), applied by whoever exports.

## Considered options

- **Running Turns through `jobs`.** Rejected: `jobs` has no per-key ordering, so the Store would still own
  one Turn at a time, and the Agent would be tied to one deployment shape.
- **Blocking in `Turn` until the session is free,** or **an inbox the running Turn drains before it
  finishes.** Rejected: the first holds a request open for as long as a Turn runs, and the second answers an
  **Input** that was outdated when the next one arrived.
- **Revoking the Claim at once on an interrupt,** or **a rollback of the interrupted Turn.** Rejected: a tool
  that finishes after the revocation has had its effect and loses its record, and a rollback would delete the
  record of effects that happened.
- **Treating an unacknowledged Turn as delivered.** Rejected: the **Acknowledgement** would then change
  nothing the **Model** sees.
- **A delivery report the channel writes to the Store.** Rejected: an application never has a path to the
  Store; the Agent is the one door.
- **Rewriting the log at compaction.** Rejected: replay and evals need the full history, and a poor summary
  could not be redone.
- **Compaction by the provider, as a block only that provider reads.** Deferred, not rejected: it ties a
  session to one provider after its first compaction and needs an opaque kind of **Content**. A **Compactor**
  returns a **Message**, so it fits later.
- **An adaptive cache retention.** Deferred: the right policy depends on prices and on the gaps in real
  traffic, which each Turn record's **Usage** will show.
- **An external agent platform or the Claude Agent SDK.** Rejected: its message, tool and caching model would
  sit beside `conversational/core`'s, and its state would not be ours to fence.
