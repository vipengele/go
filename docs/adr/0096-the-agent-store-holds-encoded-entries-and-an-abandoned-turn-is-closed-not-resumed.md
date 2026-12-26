# The agent Store holds encoded entries and an abandoned Turn is closed, not resumed

Status: accepted. It refines ADR-0058, which stands except where this record says otherwise: it replaces the
rule that a Turn whose **Claim** expired always resumes.
`0062-what-every-ai-seam-shares-lives-in-ai-core.md` supersedes the statements that a payload is the
encoding of `conversational/core`, that `Describer` is an interface of it and that `agent/core`
requires it only: the encoding and the description are `ai/core`'s. The code follows this record:
no project requires `ai/core`.

ADR-0058 fixed the Store's operations and left open what an entry carries, how a lost answer is treated, what
happens to a Turn nobody redelivers, and how the Agent learns which model it runs. They are hard to change once
a second Store implementation exists.

## The rule

- **A Store entry is an envelope around encoded bytes.** An entry carries its sequence number, its kind and a
  payload the Agent produced with the versioned JSON encoding of `conversational/core`. A Store never decodes a
  payload. What a Store must act on, such as claims, message ids and the state of a **Turn**, is a typed field of
  the operation, not parsed out of a payload. Exactness of the stored form is therefore enforced once, in the
  codec, and a conformance suite compares bytes.
- **The encoding keeps the model's bytes.** A tool input is stored as a JSON string of its exact bytes, because
  embedding it as JSON would compact and escape it and a re-sent prefix would no longer match the one the
  provider cached. Reasoning data and image data are base64; an absent value and an empty one stay distinct.
  The cacheable marks are never stored.
- **A Model is described by an optional interface of `conversational/core`.** Adapters implement
  `Describer`, whose description holds the model id and its settings and never the API key. One function,
  shared with the evals, returns it, and the Agent refuses a **Model** that does not implement it when it is
  built, so no **Turn** record has a blank model. `Model` itself keeps `Stream` alone.
- **A Store operation can have an unknown outcome.** It returns a typed error when the answer was lost after
  the operation may have applied. The Agent never retries a `Commit` on it: it ends the **Turn**, the **Claim**
  runs out, and the next **Turn** continues from the log, whichever way the lost commit went. An `Admit`
  needs nothing special, since a redelivered message id is answered from the log.
- **An abandoned Turn is closed, not resumed, when another Input arrives first.** A repeated message id over an
  expired **Claim** still resumes, as ADR-0058 says. When a different **Input** is admitted over an expired,
  unfinished **Turn**, `Admit` itself, atomically with the new **Claim**, appends an entry recording the earlier
  **Turn** as abandoned, before the new **Input**'s entry. A **Round** is one `Commit`, a tool use and its
  results together, so an abandoned **Turn**'s log holds no tool use without a result. The **Request** merges
  the user **Message**s that follow one another, tool results first, and tells the **Model** that the earlier
  **Input** was not answered. A later redelivery of the abandoned message id is answered from the log and runs
  nothing.
- **Time is the Agent's own interface.** `agent/core` declares the clock it needs, `Now` and `Sleep`, which
  `commons/clock` satisfies without being imported, so the project still requires `conversational/core` only
  (ADR-0057). Its test kit carries a manual clock.
- **The first Store contract is the part the Agent uses.** `Admit` takes a policy and has only `Reject`;
  `Renew` and `Admit` return structs, so `Enqueue`, `Interrupt` and the interruption report arrive as new
  values and fields. `Delete` and the queries for pending, idle and overdue sessions arrive with the first
  feature that calls them.

## Considered options

- **Typed entries in the Store.** Rejected: every Store would implement the exact round trip again, and a
  second implementation could drift from the codec.
- **An idempotent `Commit` with a round token.** Rejected: the resume path from the log has to exist for a
  crash anyway, so the token would be a second mechanism for the same outcome.
- **Finishing an abandoned Turn before a new Input,** or **refusing the new Input until redelivery.** Rejected:
  the first answers a message the user stopped waiting for, the second stalls the session when the provider
  never redelivers.
- **A required `Describe` on `Model`.** Rejected: it breaks every existing implementation and decorator for a
  need only the Agent and the evals have.
- **Requiring `commons/clock`.** Rejected: it adds a sibling dependency to save a fake clock of a few lines.
