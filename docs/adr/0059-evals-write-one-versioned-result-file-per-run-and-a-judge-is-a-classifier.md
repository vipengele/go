# Evals write one versioned result file per run, and a judge is a classifier

Status: accepted. It follows ADR-0057
(`0057-every-ai-capability-is-a-group-with-a-core-and-query-is-the-typed-one-shot-layer.md`), which
makes `ai/eval` the home of what every capability's evals share.

An eval scores a task, which is a prompt, tools and a model; the seam that carries it is tested, not
evaluated. So there is an eval project beside the capability that owns the task (`ai/agent/eval`, later
`ai/embeddings/eval`), over one kernel, `ai/eval`, and none under `conversational/core`.

## The rule

- **The kernel holds** the **Case**, the **Dataset**, the scorer, the **Verdict**, a runner that executes
  each **Case** several times and reports a pass rate, the result file and the comparison of two result
  files. A **Case** executed once is a **Trial**.
- **A judge is a Classifier with a rubric.** The kernel's judge wraps a `classification/core` **Classifier**
  and records its verdict, its probability when it has one and its reason; it defines no judge interface of its own, so a
  query-backed classifier, a provider's classifier such as Jev once adopted, and the escalation of one to
  the other are all judges.
  A judge without probabilities says so in its result.
- **The smallest useful agent eval has three kinds of assertion:** deterministic ones on tool use (the tool
  chosen, its arguments, the order of calls, and budgets of **Round**s, tokens and cost), curated datasets kept in
  the repository and versioned, and judge assertions. Datasets built from real sessions are redacted when
  they are built (ADR-0054), never when they are scored.
- **A run is a replay or live.** A replay answers from recorded model responses, in the stored form of
  `conversational/core`, and is cheap enough for every CI run. A live run calls the model, is gated like
  `live_test.go`, and is not a merge gate.
- **One result file per run, versioned.** It holds, in this order:
  - `schema_version`;
  - `run`: id, start and finish, the git commit and whether the tree was dirty, the runner version and the
    mode;
  - `subject`: the capability, the prompt version hash, the **Tool set** version, the model id and its
    settings;
  - `dataset`: id, version and a digest of its content;
  - `pricing`: the price table the costs were computed with;
  - `summary`: cases passed, failed and errored, the pass rate, tokens, cost and latency percentiles;
  - `cases`: each with id, version, tags and its **Trial**s, and each **Trial** with its outcome, duration,
    **Usage**, cost, the tool-call trajectory, the transcript (omitted on request) and its assertions,
    which carry the kind, expected and actual values, the result and a score, and for a judge the
    classifier's id and version, its verdict, probability, reason and **Usage**.
- **The format is defined once.** The Go types of `ai/eval` define it; a JSON Schema generated from them by
  `jsonschema` is checked in and pinned by golden tests. Within a major version a change only adds. Costs
  are stored with the price table that produced them, so an old run stays comparable.
- **A baseline comparison pairs cases by id across two files** and reports per-case and summary changes. It
  refuses two runs whose datasets differ in digest unless told to.

## Considered options

- **One eval project for every capability.** Rejected: retrieval metrics, trajectory assertions and output
  judgements share a runner and a result file, and nothing else.
- **A judge interface in the eval kernel.** Rejected: a closed question with a typed answer is a capability
  of its own, and an agent can use it too, to route an input or gate a reply.
- **A result file per case, or JUnit XML as the format.** Rejected: a dashboard reads a run as one unit, and
  XML carries neither trajectories nor judge verdicts.
- **A judge chosen up front between an LLM and Jev.** Rejected: agreement with hand-labelled cases and cost
  decide, and both fit the same **Classifier**.
