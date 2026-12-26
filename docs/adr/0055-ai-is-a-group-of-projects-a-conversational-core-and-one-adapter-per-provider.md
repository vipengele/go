# `ai` is a group of projects: a conversational core and one adapter per provider

Status: accepted. It applies ADR-0001 and ADR-0004 (a project is released alone, in a directory of
its own) and follows ADR-0052 (telemetry is a group of projects, a core and one adapter per sibling)
and ADR-0050
(`0050-postgres-is-a-project-of-its-own-on-pgx-with-pooled-and-direct-endpoints-and-a-forward-migration-runner.md`)
(postgres is a project of its own, so the SDK's graph reaches only the consumers that choose it).
`0062-what-every-ai-seam-shares-lives-in-ai-core.md` supersedes the statement that a failure is a
`conversational.Error`: the error every seam shares is `ai/core`'s. It also supersedes the statement of what
`conversational` and an adapter require: each also requires `ai/core`.

`go.vipengele.org/ai/conversational`, the project `source/ai/conversational`, is the neutral model of a
conversation with a language model, with tool use and prompt caching. `go.vipengele.org/ai/anthropic`,
`source/ai/anthropic`, is the first adapter, on Anthropic's official Go SDK. A service that switches from
one model to another by configuration changes nothing but that configuration.

`ai` is the group of the model projects: `conversational` is its first core, and a core for embeddings is
its next, each with its own adapters. A provider that offers both is one adapter project that implements each core
it supports, so `ai/<provider>` is not conversational-only.

## The rule

- **A core with no SDK, and an adapter per provider.** `conversational` requires `jsonschema` and the
  standard library only. An adapter requires `conversational`, `httpclient` and its provider's SDK.
  Adapters are siblings in the grouping directory `source/ai`, never nested in the core's directory
  (ADR-0004). The core has no registry of adapters; the application chooses its adapter (ADR-0082).
- **The model is the content-block Messages shape.** A **Message** is a role and ordered **Content**: text,
  tool use, tool result, image, reasoning. Reasoning carries the provider's own data, opaque to the core and
  returned to the provider untouched. Every provider's own shape maps onto this, which a text-only chat model
  would not.
- **The seam only streams.** A **Model** has one method, `Stream`, returning `iter.Seq2[Event, error]`. A
  whole response is `Complete`, which collects the stream through the **Accumulator**. One path per adapter
  means the two cannot drift, and the Anthropic SDK refuses a non-streaming call whose output limit implies a
  long generation.
- **Everything model-related belongs to the Model.** Temperature, output limit, thinking and cache retention
  are **Model settings**, built through the adapter's fluent builder or parsed from the settings string by the
  same builder; the **Request** carries the conversation only. The settings string never holds the API key.
- **Caching is a property of the content, placed by the adapter.** A **Prompt** block, a **Tool** and a piece
  of **Content** each carry a cacheable mark; the adapter places the provider's breakpoints from them, with the
  prompt, the tools and the conversation each taking at most one. Retention is a setting of the **Model**, not of
  a block. **Usage** reports cache reads and writes for every provider. An uncached item may vary between requests, so
  it follows the stable prefix; reasoning never breaks the leading run; the caller keeps the mark on earlier
  turns as a conversation grows.
- **Tools are typed.** A **Tool** is built from a handler over an input type, and its JSON Schema is
  generated from that type by `jsonschema`, so the schema cannot drift from the handler. The loop around the
  **Tool set** is the caller's; the adapter never runs a handler.
- **HTTP goes through `httpclient`.** An adapter takes an `*httpclient.Client` and sends every request of its
  SDK through it, so the filters and the request logging of ADR-0051 (libraries take only a redacting logger) apply. The SDK's
  own retries are off. The adapter marks each request idempotent, since a generation has no effect beyond its
  tokens, which lets the retry filter of the application's client repeat a POST; which outcomes it repeats is
  that client's retry policy, and only before the first event. The client the adapter is given has no timeout
  or bulkhead filter that holds its deadline until the response body closes, because it would cut a stream.
  Nothing falls back to `http.DefaultClient`, and the SDK reads nothing from the environment.
- **Typed errors, no content.** A failure is a `conversational.Error` with a kind (rate limited, overloaded,
  unauthenticated, invalid request, context too long, refused, unavailable, other), the status and the
  provider's request id. It carries no prompt or response text.
- **No logger.** The projects of `ai` log nothing; the `httpclient` chain logs.

## Considered options

- **A thin wrapper that exposes the SDK's own types.** One provider and no switch by configuration; every
  consumer would write against Anthropic's types.
- **Anthropic's OpenAI-compatible endpoint behind one OpenAI adapter.** One adapter for both providers, but
  the compatibility layer does not support prompt caching, which is a requirement.
- **A text-only `{role, text}` chat model.** It cannot carry tool use, tool results or reasoning.
- **A `Complete` and a `Stream` method on the seam.** Two code paths per adapter that drift apart.
- **Request-scoped model parameters.** A temperature or an output limit per call has no use here, and a
  second **Model** is cheap, since it shares the same client.
- **A hand-written schema (`json.RawMessage`) on a tool.** It can disagree with its handler.
- **The SDK's default HTTP client, or a bare `*http.Client`.** It bypasses the filters and the logging.
- **Provider-neutral cache breakpoints placed by the caller.** Breakpoints are the provider's, and the limit of
  four is its own.

## Consequences

- **Evals are a separate Feature.** An eval engine builds on `conversational` and its scripted test
  **Model**; this decision adds nothing for it.
- **Streaming internal to a provider that does not stream is the adapter's.** A later adapter that cannot
  stream builds the **Event**s from a whole response.
- **A new project needs its entries** (ADR-0050): a component, a `gomod` entry, a `use` line, a toleo module,
  a registry entry in go-vanity after its `go.mod` merges, and the `v0.0.0` tag of `conversational` pushed by hand before
  `anthropic` requires it.
- **`jsonschema` gains a `description` tag and `httpclient` a `RoundTrip` on its client**, each an additive
  release, before the projects that need them.
