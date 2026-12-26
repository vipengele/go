# What every `ai` seam shares lives in `ai/core`

Status: accepted. It supersedes these statements: ADR-0057's
(`0057-every-ai-capability-is-a-group-with-a-core-and-query-is-the-typed-one-shot-layer.md`) that
`query` reuses the **Prompt**, **Usage** and error of `conversational/core`, and that the dependency
order starts there; ADR-0055's that a failure is a `conversational.Error`, and its statement of what
`conversational` and an adapter require; ADR-0058's that `conversational/core` owns the stored form of
a **Message**; and, in ADR-0096
(`0096-the-agent-store-holds-encoded-entries-and-an-abandoned-turn-is-closed-not-resumed.md`) (the
agent store), that a **Store** payload is the encoding of `conversational/core`, that `Describer` is
an interface of it and that `agent/core` requires it only. The rest of each stands.

A **Query** is not a conversation, yet it takes a **Prompt** and **Message**s, reports **Usage** and fails with
the same kinds of error. Types that two seams share belong to neither of them.

## The rule

- **`ai/core` is `go.vipengele.org/ai/core`, package `ai`.** It has no provider SDK and requires the standard
  library only. It belongs to no capability, as `ai/eval` belongs to none.
- **It holds what every seam shares:** **Content** and its kinds, **Prompt**, **Message** and its role, the
  stored JSON form of a **Message**, **Usage**, the error and its kinds, **Model settings** parsing, and a
  model's description of itself.
- **`conversational/core` keeps what only a conversation has:** **Request**, the response and its stop reason,
  **Event**, **Accumulator**, **Tool**, **Tool set** and their digests.
- **The dependency order is** `ai/core`, then `conversational/core` and `query/core`, neither of which imports
  the other, then the layers ADR-0057 orders after them.
- **There are no aliases.** A type has one name, so `conversational` re-exports nothing of `ai`.

## Considered options

- **The shared types stay in `conversational/core`.** `query` and every adapter of it would import a
  conversation to name a prompt or an error. Rejected.
- **Aliases in `conversational/core`.** Each type would have two names, for consumers that do not exist beyond
  the first tags. Rejected.
- **A copy of the types in `query/core`.** Two error vocabularies and two retry policies, and an adapter that
  converts between them. Rejected.

## Consequences

- **The error's message begins `ai:`.**
- **`ai/core` exports what crosses the boundary:** whether a piece of content is cacheable, the encoding of a
  **Message**, and an error whose cause is printed, which must carry no prompt or response text.
- **The move lands in two pull requests with a step between them,** as in ADR-0057: `ai/core` alone, then a
  maintainer pushes `source/ai/core/v0.0.0`, then `conversational/core` and `ai/anthropic` switch together.
