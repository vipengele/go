# Vipengele Go

The Go libraries of the vipengele platform: reusable modules for building Go services and
command-line tools, each versioned and released on its own.

## Language

**Project**:
A self-contained Go module in a directory at any depth under `source/`, with the **Vanity path**
`go.vipengele.org/<path>` as its module path. Its identifier is its `<path>`, its directory
relative to `source/` (`update`, `cli/core`). A library project is released alone, by the tag
`source/<path>/vX.Y.Z` (ADR-0001, ADR-0004); an **Example** is never tagged. A project may contain
a **Nested project**; its directory contains no `go.mod` that is not a project.
_Avoid_: module in prose about the repo's layout (the Go toolchain's word, used when talking about
`go.mod` itself), repo, package

**Grouping directory**:
A directory under `source/` that holds projects and has no `go.mod` of its own (`source/cli`). It is
not a project: it is never built, tested or released, and a change inside it but outside every
project selects nothing.
_Avoid_: parent project, namespace

**Nested project**:
A project whose directory sits inside another project's directory (`source/daemon/telemetry`, the
project `daemon/telemetry` inside `daemon`). It has its own `go.mod`, **Vanity path** and tags
(`source/daemon/telemetry/vX.Y.Z`); the enclosing module leaves it out of its packages, its module zip
and its releases. The adapter wiring a project to telemetry is its nested project
`<project>/telemetry`, which requires the enclosing project and is never required by it (ADR-0060).
_Avoid_: subproject, submodule (git's word), child module

**Example**:
A project that is never tagged and demonstrates released projects, requiring them at their tags and
replacing none. It has no release notes and no **Release** (`source/examples/greet`).
_Avoid_: sample, demo, template

**Package**:
One Go package inside a project, imported as `go.vipengele.org/<project>/<package>`.
Code a project does not export lives in `internal/`.
_Avoid_: library (ambiguous between package and project)

**Vanity path**:
The module path `go.vipengele.org/<path>` of a project, where `<path>` is its directory relative
to `source/` (`go.vipengele.org/cli/core` for `source/cli/core`). It differs from the repository
path, `github.com/vipengele/go/source/<path>`, which is where the code lives and which no
consumer writes. `go.vipengele.org` serves it from the **Vanity registry** (ADR-0004, ADR-0047).
_Avoid_: import path (also names a package's path inside the module), repository path, short path

**Vanity registry**:
`configuration/registry.yaml` in the separate repository vipengele/go-vanity: the hand-edited list
of hosts and their module entries that `go.vipengele.org` serves. Each project has an entry under
`go.vipengele.org` keyed by its path relative to `source/`, naming this repository and
`source/<path>`. A new project's entry is added after its `go.mod` merges to `main`, and merging it
deploys the change; a project without one does not resolve and cannot be released (ADR-0047).
_Avoid_: module list, manifest

**Release**:
One project at one version, identified by its tag. The tag is the publication: the module proxy
serves the version from it. A release happens when the release pull request `toleo release` opens
merges to `main`: `toleo.yml` builds each project it plans, tags it and announces it, a project never
before a **Sibling** it requires. That pull request moves every sibling `require` to its planned
version and writes each project's `CHANGELOG.md`, so a tag points to a commit of `main` (ADR-0053,
`0053-projects-are-released-by-toleo.md`).
_Avoid_: publish (nothing is uploaded)

**Prefixed tag**:
The tag form `source/<path>/vX.Y.Z`. Go resolves a module in a subdirectory only from a tag
that starts with its directory path, so the tag names the repository directory, `source/`
included, and not the **Vanity path**: the project `go.vipengele.org/cli/core` is tagged
`source/cli/core/vX.Y.Z`. toleo creates it; a consumer names the module path and a version, never
the tag.
_Avoid_: version tag (a bare `vX.Y.Z` is not a release here)

**Workspace**:
The root `go.work`, which lists every project. Local work and CI build every project but the examples
through it, so a project builds against its **Sibling**s as they sit in the checkout. A release builds
without it, against the siblings' planned versions (ADR-0053,
`0053-projects-are-released-by-toleo.md`).
_Avoid_: monorepo module

**Sibling**:
Another project in this repo that a project requires, at one of the sibling's tags. The project's
`go.mod` never replaces it: the two are developed together through the **Workspace** (ADR-0053,
`0053-projects-are-released-by-toleo.md`).
A **Nested project** and the project enclosing it are siblings like any other two projects.
_Avoid_: local dependency

## Library vocabulary

These name what the `cli/core`, `cli/spec`, `cli/state`, `filelock`, `update` and `daemon` projects build (ADR-0003, ADR-0075, ADR-0019). They describe the tools
a consumer writes with the library, not this repo; **Release** above is a version of a project here,
and a tool's own releases are reached through a **Release source**.

**App**:
The identity and shell of one tool, built in its `main` from the `cli/core` project: its binary name,
environment-variable prefix, version, root command, output mode and exit codes. The tool declares
the identity once and hands the same values to `update` and `daemon`.
_Avoid_: application, program, tool (the word for the consumer's whole product)

**Identity**:
The fixed values that name one tool: its binary name, the owner and repository its releases are
published from, its environment-variable prefix and its directory name. The tool declares them once
in its `main` and hands the same values to each library it assembles, so they cannot disagree.
_Avoid_: config (values a user supplies), name (one of its values), metadata

**Build info**:
What a tool's binary reports about its own build: its version, commit and build date, and the Go
toolchain, operating system and architecture it was built for. The `version` command prints it, and
its JSON form, versioned by a `schema` number, is a contract the `cli/core` project owns and
`update` reads (ADR-0007).
_Avoid_: version info (the version is one field of it), metadata, build metadata (a `+suffix` on a
version)

**Dev build**:
A binary whose version is not a release: anything but `vMAJOR.MINOR.PATCH`, optionally with a
prerelease, that is not a Go pseudo-version. An unknown version, a pseudo-version and a version
carrying build metadata are all dev builds (ADR-0007). `cli/spec/version` implements the rule (ADR-0069).
_Avoid_: debug build, snapshot, local build (a tagged release built locally is not a dev build)

**Env**:
The surroundings a command reads, passed in explicitly: environment variables, the standard
streams and the working directory. Code takes an `Env`, never `os.Getenv` or `os.Stdout`, so tests
substitute it. An `Env` also answers, per standard stream, whether that stream is a terminal;
anything that is not a terminal file, such as a buffer in a test, is not one. An `Env` also
delivers the interrupt signals the process receives, as a channel (`Interrupts`) that `cli/core`
fills from SIGINT and SIGTERM (ADR-0070). An `Env` does not
carry the platform directories: `cli/spec/paths` resolves them (ADR-0009).
_Avoid_: environment (also means a deployment such as staging), context (`context.Context`), config
(values loaded from a file or flags)

**Directory kind**:
One of the six directories a tool keeps its files in: config, state, cache, data, log and runtime
(the **Runtime directory**).
`cli/spec/paths` resolves one directory for each kind from the **Identity**, the operating system's
layout and the environment (ADR-0009).
_Avoid_: directory type, location, path (a resolved directory is a path, the kind is what it is
for)

**Paths layout**:
The set of conventions that decides where each **Directory kind** is placed: the XDG layout, the
macOS layout under `~/Library`, or the Windows layout under `%AppData%`. By default it follows the
operating system, and a tool can choose one for every system it ships for (ADR-0039).
_Avoid_: platform, OS layout, directory scheme

**Home**:
The single root under which every **Directory kind** is a subdirectory (`config`, `state`, `cache`,
`data`, `log`, `runtime`). It is set by the `Home` option or by the environment variable
`<PREFIX>_HOME`, and is used as given, without the directory name appended (ADR-0009). _Avoid_: home
directory (the user's own, `~`), root, base directory

**Configuration**:
The values a user supplies to a tool, read into one struct whose fields are its **Key**s and whose
initial values are the defaults. Each **Provider** is a layer above the defaults, and the value of a
**Key** is the one from the highest layer that sets it (ADR-0012).
_Avoid_: settings, options, **Identity** (values the tool fixes in its `main`)

**Provider**:
One layer of **Configuration**: a source of values for **Key**s, such as a YAML file, environment
variables or the **Flag**s a command line set. Providers are applied in order and a later one
overrides an earlier one (ADR-0012).
_Avoid_: source (also the **Release source**), loader, backend

**Key**:
The name of one value of a **Configuration**: a dotted path with one segment per level of nesting
(`server.max_retries`), in snake_case. Matching ignores case, `-` and `_` within a segment, so every
**Provider** may spell it in its own convention (ADR-0012).
_Avoid_: name, path (also a directory), property

**Origin**:
Where the value of a **Key** was read: a file and line, an environment variable, a **Flag**, or
`default` when no **Provider** set it. Error messages and the report of a loaded **Configuration**
name it (ADR-0012). The report lists, for each **Key**, its effective value and its Origin; an entry
of the report is a Source, a **Key**'s value together with its Origin, never a **Provider**.
_Avoid_: location, provenance

**Default file**:
A commented file holding every **Key** of a **Configuration** at its default value, written for the
user to edit. A tool creates it on first run or not at all, and an existing file is never replaced
(ADR-0012).
_Avoid_: template, sample config, example file

**Removed key**:
A **Key** a **Configuration** has dropped, paired with a hint telling the user what to write
instead. A **Provider** that finds one reports the hint in place of the generic unknown-key error
(ADR-0012).
_Avoid_: deprecated key, renamed key, legacy key

**Command**:
One named action of a tool (`version`, `update`), described as data in `cli/spec`: its name,
descriptions, **Flag**s, subcommands and what it does when run. Any project contributes Commands
and the **App** runs them; a Command names no CLI framework (ADR-0005).
_Avoid_: subcommand (a Command nested under another), handler, action

**Flag**:
One named option of a **Command**, with a type, a default and a usage string. A Command declares
its Flags and reads their values from the **Invocation** (ADR-0005).
_Avoid_: option, switch, argument (a positional value, not a Flag)

**Invocation**:
One execution of a **Command**: the Flag values parsed, the positional arguments and the **Env** it
was run with. A Command is reusable and an Invocation is not (ADR-0005).
_Avoid_: call, run, context (`context.Context`)

**Output mode**:
How one **Invocation** presents its output: more or less detail than the default, JSON or text, and
whether colour is allowed, which is decided for the standard output and the standard error
separately. It is decided for the Invocation from the standard flags the **App** takes and the
**Env**, and a **Command** reads it rather than parsing those flags itself.
_Avoid_: format (JSON or text is one part of it), verbosity, log level

**Message**:
A line a **Command** writes about the run itself, such as progress, a warning or an error it shows,
as opposed to what it produces. It goes to the standard error, styled by the **Output mode**, and
quiet silences it except for errors (ADR-0013).
_Avoid_: log, print

**Log level**:
The minimum severity a log record needs to be written by the process-wide logger: debug, info, warn
or error. An **App** has a logger only when it opts in, and the level is the one setting of it that
a user chooses. It is not the **Output mode**, which governs what a **Command** presents of its
**Message**s and **Data**, and a **Message** is not a log record (ADR-0018).
_Avoid_: verbosity, output mode (the **Output mode** is how a **Command** presents its output)

**Data**:
What a **Command** exists to produce: the text or JSON a user or a script reads from the standard
output. It is written as given, unstyled, and no **Output mode** suppresses it (ADR-0013).
_Avoid_: result, output (the **Output mode** covers both streams)

**Envelope**:
The JSON object a **Command** writes as **Data** in a JSON **Output mode**, and an HTTP server of
the platform writes as the body of its own responses: a flat object whose first key is the **Schema**
and whose remaining keys are the writer's own (ADR-0014, ADR-0049). `commons/envelope` writes it.
_Avoid_: wrapper, payload

**Schema**:
The integer first key of an **Envelope**, the version of the shape of its keys. Adding a key keeps
it; renaming, removing or retyping a key increments it (ADR-0007, ADR-0014).
_Avoid_: version (a key of its own in some payloads)

**Hook**:
A function the **App** runs before or after every **Command** it runs, given the **Invocation** and
the Command's path and **Annotation**s. It belongs to the tool, not to the Command, so a Command
shared by several tools carries none; an update check is one (ADR-0068).
_Avoid_: middleware, callback, interceptor

**Annotation**:
A key-value note on one **Command**, read by the **App** and its **Hook**s, never by the Command's
own run: one key exempts a Command from the update check. It applies to the Command that carries it,
not to its subcommands.
_Avoid_: tag (a **Prefixed tag** is a release), label, metadata

**Exit code**:
The number a tool's process ends with. 0 is success, 1 a general error, 2 a command line the tool
does not accept, 130 an interruption; a tool gives 3 through 125 to its own errors (ADR-0010). A run
function reaches 2 by returning a `spec.UsageError` (ADR-0015), or by `spec.Coded(2, err)` on a
**Command** annotated `spec.ExitsTwo` (ADR-0043); elsewhere a code it chooses is ignored.
_Avoid_: status, return code, error code (a code inside an error's own text)

**Reported error**:
An error whose message a **Command** has already shown to the user, so the **App** ends the process
with its **Exit code** without printing it again (ADR-0010).
_Avoid_: silent error, handled error

**Error layer**:
One wrap's own text in an error chain: what a wrapping error adds in front of the error it wraps.
The **App** prints a top-level error as its layers, outermost first (ADR-0011).
_Avoid_: level, frame, cause (the error a layer wraps)

**Release source**:
Where a tool's own published releases come from, behind the `update` project's `Source` interface:
it lists releases and serves the assets of one. It does not choose among them; version comparison
(`cli/spec/version`) and asset selection do.
_Avoid_: update server, registry, feed, repository

**Channel**:
A stream of a tool's releases an installation follows: stable, beta or edge. Each receives every
release of the ones before it, so edge receives all of them. A release's channel is the higher of
what its tag and its pre-release marking say; a tool that follows a lower channel than the version
it runs stays on that version until a release of its channel sorts above it (ADR-0027).
_Avoid_: track, ring, stream, pre-release (a **Channel** is followed, a pre-release is a property of one release)

**Managed binary**:
The installed executable of a tool, the file `update` replaces atomically with a verified staged
binary. For a daemon it is also the file the **Service** starts, which makes pending, confirm and
rollback states of the replacement visible to the service supervisor.
_Avoid_: executable, artifact, current binary

**Externally managed install**:
A **Managed binary** whose file a package manager or a container image owns, so `update` refuses to
replace it and names the owner and the command that updates it instead. Detected on the path the
executable resolves to after symlinks, or, for a container, from the environment and the
filesystem.
_Avoid_: managed install, package-managed install, foreign install

**Update check**:
The background look at the **Release source** for a newer release than the running one. It runs only
when it is eligible: the binary is not a **Dev build**, the process is not in CI, stderr is a
terminal, the tool has not disabled it, the user has not opted out through `<PREFIX>_NO_UPDATE_CHECK`,
and the check interval has passed since the last **Check attempt**.
_Avoid_: update poll, version check, ping

**Check attempt**:
An **Update check** that ran to an outcome: a newer release, none, or a failure, including a request
to the **Release source** that timed out. A check stopped because its command ended, whether
cancelled or past the bound the process waits for it, is not an attempt and does not restart the
interval.
_Avoid_: try, run, last check (when a cancelled check is meant)

**Notice**:
The one line on stderr, after an eligible command, naming a newer release than the running one. The
check interval bounds **Check attempt**s, not Notices: a check cut off by the **Check wait** is no
attempt, so the next command can show the stored release again.
_Avoid_: banner, nag, alert

**Check wait**:
The bound on how long the background **Update check** may delay a command's exit. When it passes,
the check is cancelled and is not a **Check attempt**.
_Avoid_: timeout, grace period (the **Host**'s stop bound)

**Update state**:
What `update` remembers between runs: the time of the last **Check attempt** and the latest release
version it saw. Losing or corrupting it costs one extra **Update check**, nothing more (ADR-0081).
_Avoid_: cache, update config

**Watermark**:
The highest version a tool has applied. An update below it, or below the version the tool runs if
that is higher, is a downgrade: it is refused unless the user asks for one explicitly, and a release
below it is never announced as an update. Rolling back an update does not lower it (ADR-0027).
_Avoid_: high-water mark, pin, minimum version

**Trusted key**:
A minisign public key a tool compiles into its `update` configuration. A release is authentic when
its **Checksums signature** verifies against one of them. Trusted keys come from the tool's code
only, never from its environment or configuration (ADR-0024).
_Avoid_: release key, signing key (the secret half, which only the tool's release pipeline holds)

**Checksums signature**:
The detached minisign signature over a release's checksums file, published beside it as
`<checksums asset>.minisig`. It authenticates the checksums file, which in turn vouches for every
archive it lists (ADR-0024).
_Avoid_: asset signature, manifest signature

**Pending update**:
A replacement of a daemon's **Managed binary** that has been installed and that the daemon has not
yet confirmed or abandoned. It is recorded with the version it replaces and the version it installs
(ADR-0033).
_Avoid_: staged update (a staged binary is not yet installed), in-flight update

**Boot attempt**:
One start of the updated build of a daemon while its **Pending update** is unsettled. Each start is
counted before the build is judged, and a build that has been started more than the allowed number
of times without a **Confirm** is rolled back (ADR-0033). A start that is stopped while a member of the
**Host** waits, by its **Member status**, is taken back out of the count; one that is killed is not
(ADR-0099).
_Avoid_: retry, restart (the service manager's act), crash

**Confirm**:
The daemon's statement that the updated build works, made once the **Host** is ready and every member
runs or has completed, by its **Member status**. It settles a **Pending update** for good, and is refused
unless the running version is the one the update installed (ADR-0033, ADR-0099).
_Avoid_: acknowledge, commit, accept

**Rollback**:
Putting the previous **Managed binary** back in place of an updated one that did not **Confirm**,
and then recording that it was done. It happens when the **Boot attempt**s run out, when the build
reports its own failure, when the service does not run at the end of the update command's wait, or when an
operator runs `update-rollback` (ADR-0100), never after a **Confirm**: a later failure is an ordinary
crash. It does not lower the **Watermark** (ADR-0027, ADR-0033).
_Avoid_: revert, downgrade (a downgrade is a chosen older version), undo

**Update status**:
The operator's view of a daemon's **Pending update** record: where its self-update stands (idle,
pending, confirmed, rolled back, or unknown when the record cannot be read), the versions and
**Boot attempt**s it holds, and the release **Channel** and **Watermark** the tool follows. It is
shown beside the **Health snapshot** and never changes it (ADR-0036).
_Avoid_: update state (what `update` remembers between checks), update health, self-update report

**Health check**:
A named function that reports whether one thing the daemon depends on works, run when a **Health
snapshot** is taken and never in the background. It belongs to **Liveness**, **Readiness** or both;
without a choice it is a **Readiness** check, and it passes or fails with an error and a duration.
_Avoid_: probe (the orchestrator's request, not the check), heartbeat, ping

**Liveness**:
Whether the process itself is working, answered by the **Health check**s of that kind alone. It
carries only what the process knows of itself, never a downstream dependency, and a failure means
the process should be restarted.
_Avoid_: aliveness, health (the whole model, not this question)

**Readiness**:
Whether the daemon can take work now, answered by the **Health check**s of that kind. A failure
means traffic should wait, not that the process should be restarted. It fails while the **Member
status** of any member is waiting.
_Avoid_: availability, healthy

**Health snapshot**:
The result of running every **Health check** once: each check's result, whether the daemon is live
and ready, the overall state (`ok`, `unready` or `down`), when it started and how long it has run.
Taking one never fails.
_Avoid_: health report, status (the name of the route and the command that show it)

**Grace period**:
The single time budget a shutdown shares: the members of a **Host** are stopped one after another
within it, and one that has not stopped when it ends is reported as timed out.
_Avoid_: timeout, deadline, shutdown timeout

**Reload**:
A daemon reading its configuration again while it runs, on SIGHUP, and offering the new
configuration to each member of a **Host** that accepts one. A configuration
that fails validation is refused and each keeps the one it holds; one that cannot take an accepted
configuration ends the run as a failed start does. Not available on Windows (ADR-0083).
_Avoid_: hot reload, refresh, restart (a restart replaces the process)

**Service**:
A daemon registered with the operating system's service manager (systemd, launchd, the Windows
service control manager), started, stopped and restarted by it. Installing, removing and querying
a Service are the `daemoncmd` commands.
_Avoid_: daemon for the registration (the daemon is the program, the Service is its registration),
unit, agent, microservice

**Readiness notification**:
A **Service**'s message to the operating system's service manager that it is ready, that it is
stopping, or, repeatedly, that it is alive. It tells the manager about the process and is not the
**Readiness** answer a **Health snapshot** gives; the alive message is sent only while **Liveness**
holds. Only systemd receives it, and only on Linux (ADR-0088).
_Avoid_: heartbeat, ping, readiness (the **Health check** question)

**Socket activation**:
The service manager opening a **Service**'s listening sockets and handing them to the process at
start, so the sockets exist before the process is ready and outlive its restarts. A daemon that is
not activated this way opens its own (ADR-0088).
_Avoid_: socket passing, inherited listener (the socket handed over, not the mechanism)

**Lock**:
Exclusive ownership of a **Lock file** that the operating system gives to one process at a time and
takes back when that process exits, however it exits. A daemon holds one so only one instance runs,
and `update` holds one so only one check or replacement of the **Managed binary** runs at a time
(ADR-0019).
_Avoid_: mutex (guards memory inside one process), semaphore, pidfile (the **Holder record** is not the Lock)

**Lock file**:
The file a **Lock** is taken on. Its existence means nothing: the file may be left behind by a
process that has exited and the next process takes the Lock on it as usual (ADR-0019).
_Avoid_: pidfile (the **Holder record** is a separate file), lockfile

**Instance lock**:
The **Lock** a daemon takes so that only one instance of a tool runs at a time for one **Runtime
directory**. The Lock alone decides which instance runs; a second instance fails fast, without
waiting, with an error that says an instance is already running (ADR-0080).
_Avoid_: singleton, pidfile, mutex

**Holder record**:
A file beside the **Instance lock** in which the running instance writes its process id, so that the
error of a second instance can name the process. It describes the holder and never decides who
runs; it may be missing, stale or unreadable (ADR-0080).
_Avoid_: pidfile (a pidfile is also the lock), lock file (the **Lock file** is the file the Lock is
taken on)

**Runtime directory**:
The directory of a tool that holds the files of its running instance, the **Instance lock** and the
**Holder record**. It is resolved by `cli/spec/paths` like the other directories and persists
across logins (ADR-0009, ADR-0080).
_Avoid_: XDG_RUNTIME_DIR (the system removes it at logout), tmp directory, run directory

**Driver**:
The library's adapter to one operating system's service manager, which turns a described **Service**
into that manager's own registration and drives it.
_Avoid_: backend, provider, plugin

**Service state**:
The condition of a **Service** as the library reports it: unknown, not installed, stopped, starting,
running or failed. Unknown means the service manager could not say.
_Avoid_: status (the report as a whole), health

**Clock**:
The source of the current time and of the waits measured against it, behind the `commons/clock`
package's `Clock` interface: `Now`, `Sleep` and `AfterFunc`. `clock.System()` is the clock of the
operating system, and a test passes the manual clock of `commons/clock/clocktest`, which moves only
when the test advances it (ADR-0040).
_Avoid_: timer (one pending call of a **Clock**, not the clock), time source, scheduler (what runs
work on a schedule, not what tells the time), timeout (a bound a caller puts on a wait)

**Policy**:
A named object that executes an operation under a `context.Context` and returns its result,
applying one resilience behaviour (a timeout, a retry, a circuit breaker, a rate limiter or a
bulkhead) through the shared contract of the `resilience` project: `resilience.Policy`, its `Do`
method, and the generic `resilience.Execute` for an operation that returns a value. A Policy refuses
a call with a typed refusal error and rejects bad options with a typed configuration error
(ADR-0042).
_Avoid_: middleware (a **Filter** wraps one request of the HTTP client), decorator, interceptor
(both name how a behaviour is attached, not the behaviour), strategy (a Policy is the behaviour
itself, with a name and events)

**Policy set**:
The object of the `resilience` project that creates **Policy**s by kind and name and holds them: one
policy per kind and name, named `<name>/<kind>`. It resolves a policy's configuration from layers,
the built-in defaults, the defaults of its kind, the configuration of its name and an override given
when the policy is first created, and forwards the events of every policy it created to its own
listeners (ADR-0046). There is no process-wide one.
_Avoid_: registry, container, factory (it holds what it creates), manager

**Pipeline**:
The **Policy** a **Policy set** builds for a name by composing the policies of the kinds configured or
created under it in the fixed order retry, circuit breaker, rate limiter, timeout, bulkhead, the first
outermost. `resilience.Compose` is the composition it uses.
_Avoid_: chain, stack, middleware chain

**Call override**:
A decision a caller supplies for one call of a **Policy** in place of the one the policy was
configured with: which outcomes a retry repeats, how long it waits before the next attempt, or what
the circuit breaker counts as a failure. It travels in the `context.Context` given to the call and
changes nothing of the policy itself (ADR-0045).
_Avoid_: per-call option (an option configures a policy when it is built), request-scoped config,
policy override (the policy set's **override** at creation replaces configuration for the policy's
whole life)

**Contract schema**:
The JSON Schema generated from the Go types a consumer writes as JSON, committed by the consumer and
published as a versioned contract that readers generate their own types from. The `jsonschema`
project produces it, and a consumer's test fails when the committed file differs from what the types
generate (ADR-0044).
_Avoid_: Schema (the integer first key of an **Envelope**), type definition, API spec

**Enum source**:
The method a named string type implements to return its allowed values, which every field of that type
inherits into its **Contract schema**. It is the only place the values are declared (ADR-0044).
_Avoid_: enum tag, value list

## Host vocabulary

These name what the `host` project builds: the one object of a process that sets up what its work
shares and runs that work. `httpserver` serves on it, `daemon` adds **Companion**s to it and `cli/core`
runs a command line on it as a **Hosted task** (ADR-0065). A daemon is a **Group** of members on a
**Host**.

**Host**:
What sets up a process's configuration, logging and **Root context** and runs its **Hosted
service**s and **Hosted task**s until the last one stops, stopping the others when one fails. It is
passed to what needs it and never looked up.
_Avoid_: application, container, server (an HTTP server is one **Hosted service**), manager

**Hosted service**:
Something a **Host** starts that runs until it is told to stop, such as an HTTP server. Stopping by
itself is a failure.
_Avoid_: service alone (a **Service** is a daemon's registration with the operating system), runner,
component

**Hosted task**:
Something a **Host** starts that runs until its work is done, such as a command. Finishing is
expected.
_Avoid_: task alone (a **Task** is a step of a **Job**), one-shot, job

**Member status**:
How far a member of a **Host** has got: starting, waiting, running, completed or failed. A **Hosted
service** reports itself as running once it does its work, or as waiting, with a reason, for something
outside the build; the **Host** sets the others and keeps the latest, which can be read at any time
(ADR-0099).
_Avoid_: health (what a **Health check** answers), service state (a **Service**'s, as the operating
system reports it), started

**Companion**:
A **Hosted service** that supports the others, such as signal handling or the registration with the
operating system's service manager, and never keeps the **Host** running.
_Avoid_: sidecar (a container), helper, plugin

**Group**:
Hosted services and tasks started in order, stopped in reverse and treated as one, itself a Hosted
service or task. A daemon is a Group, and its members are the units of its long-running work
(ADR-0065).
_Avoid_: supervisor, module

## HTTP server vocabulary

These name what the `httpserver` project builds: a hardened `*http.Server` that a service serves until
its context ends, shared by a standalone service and by a daemon (ADR-0049).

**Request ID**:
The identifier of one HTTP request, taken from a well-formed inbound `X-Request-Id` or generated, and
carried in the request's context as a **Context property**, on the response and in the log records of
that request. It names one request at one server and does not cross to the services that server
calls. What follows an operation across services is its **Correlation ID** (ADR-0064).
_Avoid_: correlation id (the header `X-Correlation-Id` carries the **Correlation ID**, not the
Request ID), trace id (a trace belongs to telemetry and may carry the Request ID, not the other way
round)

**Rejection**:
A refusal of an HTTP request by the server: a status, a stable code, a message safe to show, the
protocol headers its raiser requires and the cause, which is never rendered. The server's own checks
make Rejections, and a handler returns one. *Unauthenticated* is a caller whose identity could not be
established (401); *unauthorized* a caller who is known but not allowed (403) (ADR-0049).
_Avoid_: error response (the **Error handler**'s output, not the refusal), failure

**Error handler**:
A link of the ordered chain a service gives its HTTP server to answer **Rejection**s: it has an order,
says whether it handles a given Rejection and, if so, sets the response's status, headers and body.
The first that handles a Rejection answers it. The built-in link, last, writes the **Envelope**; a
service may add problem details, or its own; an authenticator adds its own for its scheme (ADR-0049).
_Avoid_: exception handler, error middleware, error renderer

**Operation**:
One method and path an OpenAPI document declares. A server driven by documents exposes its Operations
and its health endpoints and nothing else (ADR-0067).
_Avoid_: route, endpoint

**Open operation**:
An **Operation** whose document asks for no security, so a caller without credentials reaches it.
_Avoid_: public endpoint, anonymous operation

**Authorizer**:
What the application gives a server driven by documents to decide whether an authenticated **Principal**
may run an **Operation**, from the Operation and the security its document declares. An authenticator says
who is calling, an Authorizer what they may do (ADR-0097).
_Avoid_: guard, policy, permission check

**Controller**:
A value that lists the **Operation**s it handles, each with its handler.
_Avoid_: resource, router, service

**Mock case**:
A written answer for one **Operation**, with the values of the request it is for. The case that fits a
request and names the most values answers it; one that names none is the general answer of its Operation
(ADR-0098).
_Avoid_: example (what a document shows its reader), stub, fixture

**Drain**:
The part of an HTTP server's stop in which requests already accepted finish within the **Grace
period** before the remaining connections are closed (ADR-0021, ADR-0049).
_Avoid_: graceful shutdown (the whole stop, of which the Drain is one step), flush

## Postgres vocabulary

These name what the `postgres` project builds: connections to a Postgres database, some of them
behind a connection pooler, and a runner that applies a service's schema changes in order.

**Pooled endpoint**:
The address of a database through a connection pooler that shares server connections between
clients, so consecutive statements of one client may run on different server connections. It carries
application traffic and holds no session state for the client.
_Avoid_: pooler URL, proxy endpoint, read endpoint

**Direct endpoint**:
The address of a database that gives each client its own server connection for as long as it holds
it. It carries what needs a real session, such as the **Migration** runner's lock.
_Avoid_: primary URL, unpooled endpoint, admin endpoint

**Migration**:
One forward change to a database's schema, a file with a version and a name, applied once and never
changed after it is applied. There is no reverse **Migration**; a mistake is corrected by the next one.
_Avoid_: revision, changeset, down migration

**Migration ledger**:
The record in the database of every **Migration** applied to it, each with the fingerprint of its
file and when it was applied. The runner reports the state of a database from it and refuses a
**Migration** whose file no longer matches its entry.
_Avoid_: migrations table, history table, schema version

## HTTP client vocabulary

These name what the `httpclient` project builds: a fluent client that sends a request through a
chain of **Filter**s to an **Engine** (ADR-0041).

**Engine**:
The component that owns connections and speaks the wire protocol for `httpclient`. The default is
`net/http`'s `Transport`; any other is an adapter in a project of its own under
`source/httpengine/<name>`, and a caller's own `*http.Client` can be adopted as one. An Engine is
the innermost **Transport**: it sends the request and returns the response (ADR-0041).
_Avoid_: client (the fluent API is the client), stack, protocol implementation

**Transport**:
`httpclient`'s own interface, one request in and one response out: `RoundTrip(*http.Request)
(*http.Response, error)`. An **Engine** and every **Filter** implement it, and an
`http.RoundTripper` already is one, with no adapter (ADR-0041).
_Avoid_: round tripper (the standard library's name for the same shape), connection (an **Engine**
owns those)

**Filter**:
A **Transport** that holds another Transport and adds behaviour to each request and response, such
as retry or authentication. The chain of Filters sits between the fluent client and the **Engine**,
and it belongs to an HTTP client: a **Hook** is applied around a **Command** of an **App**, and the
two share nothing (ADR-0041).
_Avoid_: middleware, interceptor (a **Hook** is avoided under those names too), decorator

**Terminal**:
The call that ends a request built on the fluent client and sends it: one decodes JSON into a value,
one returns text, one returns nothing, and one returns the response for the caller to read and
close. A request sends nothing until a Terminal runs. A Terminal that decodes or discards the body
closes it and turns a status of 400 or above into a **Status error**; the one that returns the
response never does.
_Avoid_: executor, send method

**Status error**:
The error a Terminal that owns the body returns for a status of 400 or above. It carries the
method, the status, the response, with a capped part of the body buffered so it can still be read,
and the request URL.
_Avoid_: HTTP error, API error

**Token source**:
What obtains an OAuth2 access token for `httpclient`'s authentication **Filter**, by calling a token
endpoint. The one that ships authenticates with a client's credentials. The Filter asks it for a
token when the **Token store** holds none, or one that is due for replacement, expired or rejected; a
token that is only due is still sent in the meantime.
_Avoid_: token provider, authenticator (an `httpserver` term)

**Token store**:
Where the authentication **Filter** keeps the current access token and its expiry. The caller can
replace it, to share a token between clients or to keep one beyond the process.
_Avoid_: token cache

**Bound origin**:
The origin (scheme, host and port) an access token may be sent to: the one the caller names, else the
base URL of the client the Filter sits in. A request to any other origin carries no token.
_Avoid_: audience, token scope (OAuth2 scopes name permissions, not hosts)

## GitHub client vocabulary

These name what the `github` project builds: a client for GitHub's API on `httpclient` (ADR-0101).

**API origin**:
The origin (scheme, host and port) of the GitHub API a client is built for. A GitHub credential the library sends goes
there and nowhere else, and an API request redirected to any other origin is refused. The web host
that serves release pages and downloads is not the API origin.
_Avoid_: API host (the scheme and the port count too), GitHub host

**Read client**:
The GitHub client that has no method that writes, so code that holds one cannot post, whatever its
token allows. It is built from a token or from none, never from an **App credential**.
_Avoid_: read-only token (the token may well be able to write), public client

**Write client**:
The GitHub client that has every read of the **Read client** and the writes. It is built, by name,
from a token or an **App credential**.
_Avoid_: admin client, full client

**App credential**:
What a GitHub App authenticates with: its private key, exchanged for an **Installation token**. It
lives in a package of its own, so that code which must not reach the key is kept from it by its
imports.
_Avoid_: App token, machine token

**Installation token**:
The short-lived token GitHub gives for one installation of an App, narrowed, when the caller asks, to
named repositories and permissions.
_Avoid_: App token, session token

## Execution context vocabulary

These name what `commons/execctx` builds: values that every piece of work in a service runs under,
carried in its `context.Context`, across the services it calls and into its log records.

**Execution context**:
One node in a hierarchy of units of work, carried in the work's `context.Context`, like a span. It
is fixed at creation with its ID, its **Entry point**, the time it started and its parent, and it
holds the **Context property** values set on it. It is ambient because every function of the
platform's code is handed the `context.Context` that carries it, so code reads it without a
parameter of its own. A process's work starts under a **Root context**, and each unit it enters
below that is a child. It is closed when its work ends. Every log record carries the values of its
whole chain (ADR-0056).
_Avoid_: ambient context, span (a telemetry span is exported and timed; an Execution context is
neither), request context (the `context.Context` of one HTTP request), context alone
(`context.Context`)

**Root context**:
The one **Execution context** of a process with no parent, started once by the process's entry point
and frozen from then on. It has no **Correlation ID**.
_Avoid_: global context, background context (`context.Background()`)

**Remote parent**:
The parent of the **Execution context** a service starts for a request another service sent: it holds
only the ID of the **Upstream service**'s Execution context (`X-Upstream-Id`, logged as `upstream_id`).
No **Context property** crosses with it, and its start and **Entry point** are unknown. It sits
between the Execution context of the server's base context and the one started for the request.
_Avoid_: upstream context, caller context

**Correlation ID**:
The one identifier of an operation across every service that takes part in it. The first participant
creates it and every service forwards it unchanged (`X-Correlation-Id`, logged as `correlation_id`),
so one search returns the records of the whole operation. It is a label and carries no authority.
_Avoid_: trace id (a trace belongs to telemetry), request id, the ID of an **Execution context**

**Upstream service**:
The service that sent the request being handled: the caller. A **Downstream service** is one this
service calls: the callee. This is the direction of the call, not the reverse sense a proxy gives
"upstream".
_Avoid_: caller service, parent service, source service

**Service name**:
The name of the service a process runs as, set on the **Root context** when the process starts and
read from any node below it; a node below may name its own, which its descendants read. `httpclient` sends it in `X-Upstream-Service` to every service it
calls, and `httpserver` keeps the name it receives as the **Context property** `upstream_service`.
It is a label for finding records and carries no authority.
_Avoid_: service id, application name

**Unit of work**:
The **Execution context** that starts an operation, with a **Correlation ID** of its own unless it
continues one received. Its children inherit the ID.
_Avoid_: isolated context, transaction

**Entry point**:
Where an **Execution context** was started: the function, file and line of the code that started it.

**Context property**:
One named, typed value set on an **Execution context** and read through its chain, from the nearest
node that holds it. A value set on a node is seen by its descendants, never by its parent, and it
never leaves the process.
_Avoid_: attribute (an `httpclient` Attribute belongs to one request of the client), baggage (a
wire format), tag, label

## Security context vocabulary

These name what `commons/securityctx` builds: who a piece of work runs as, carried in its
`context.Context` and written into its log records (ADR-0095).

**Security context**:
What a piece of work runs as: a **Principal**, its own ID, the ID of the **Execution context** it was
established in, when and where it was established, and the Security context it was run from, when it
was. It begins where the work is authenticated, which can be later than where the work began, and a
unit of work can hold several, in sequence or nested. It says who, not what that identity may do.
A `context.Context` that holds none grants nothing: absence is never read as a system actor.
_Avoid_: session (a user's sign-in, which is one way a user Principal is established), identity
(the Principal alone), auth context, permission set

**Principal**:
Who a **Security context** names: a user, identified by an ID, or a system actor, identified by the
service it belongs to. It answers whether it has a **Claim**, and an application may supply its own
Principal to do so; one that supplies nothing has none (ADR-0066).
_Avoid_: subject, account, anonymous principal (there is none: a context that holds no
Security context is how unauthenticated work reads)

**Claim**:
Something that can be true of a **Principal**, a type and a value: the scope `pets:write` is one. Whether
the Principal has it is answered when it is asked, not recorded when the Principal is authenticated.
_Avoid_: permission, role, authority (each is at most a type of Claim)

**Establish**:
To create a **Security context** for work that has been authenticated. The code that establishes one
answers for having authenticated the **Principal**: an authenticator, or the code that runs a job or
verifies a call from another service. Nothing but its constructors builds a **Security context**.
_Avoid_: login, create, set

**Run as**:
To run a function under a new **Security context** whose **Principal** is another one, run from the
current one. Only a system actor may do it: a user never changes who it runs as.
_Avoid_: impersonate, switch user, sudo

## Telemetry vocabulary

These name what the `telemetry` projects build: the setup of tracing, metrics and logs for one process,
and the wiring of the platform's other projects to it (ADR-0052).

**Redacting logger**:
The one logger type the platform's libraries accept. It is built from a destination and its redaction
rules, so every record it writes, and every byte written to its writer, has passed the redactor, and it
holds no way to hand back a plain `slog.Logger`. A record is handed to an extra destination, such as
the telemetry log exporter, only after it has been redacted (ADR-0051).
_Avoid_: safe logger, secure logger, logger (the plain `slog` type, which a library does not accept)

**Telemetry**:
The tracer, meter and logger providers of one process, built from one configuration, with the one
operation that flushes and stops them. A process whose configuration is disabled has a Telemetry that
does nothing and costs nothing (ADR-0052).
_Avoid_: observability, instrumentation (the code that records into it), OTel setup

**Exporter**:
The destination a **Telemetry** sends its traces, metrics and logs to, chosen by configuration: an
OTLP endpoint over gRPC or HTTP, standard output for development, or none. One Exporter serves all
three signals of a process (ADR-0052).
_Avoid_: backend, sink, collector (the receiving program, not the choice)

## Jobs vocabulary

These name what the `jobs` projects build: deferred work that runs at chosen times on a worker service,
woken from outside the database so that a scale-to-zero database and scale-to-zero services stay asleep
between runs (ADR-0094, `0094-jobs-is-a-group-of-projects-woken-from-outside-the-database.md`). The one
project, `jobs/core`, holds the model, the seams, the wire contract and an in-memory store. The **Job
service**, the **Job worker** and the **Schedule**s are decided and have no code.

**Job**:
One execution of a **Job spec**: a unique identifier the **Job service** assigns and an ordered list of
**Task**s that run one after another. It is created through the **Job service**, recorded in its
database and carried out by one or more **Job worker**s. A job is pending, running, succeeded or failed;
it is read as timed out while its current **Task**'s **Lease** has expired, and that is never stored. A
**Job** of a **Schedule** is shown as its spec's name and the number of its occurrence.
_Avoid_: task (a step of a **Job**), message, event

**Job spec**:
The immutable definition of a **Job**: a name for display, tags a dashboard filters by, an idempotency key
unique across the service, and the **Task spec**s in order. It belongs to whatever created it, a create
or a **Schedule**, and has no life of its own.
_Avoid_: template, definition, workflow

**Task spec**:
The definition of one **Task**: a name for display, the **Namespace** it runs in, a kind, a payload, a
timeout, an attempt limit and a backoff.
_Avoid_: step

**Task**:
One step of a **Job**, the run of a **Task spec**, and the unit a **Wake-up** delivers to a **Job
worker**. A **Task** is waiting until the one before it has succeeded, and only then due; it is executing
while a **Job worker** holds its **Lease**. A **Task** that succeeds stores a result that later
**Task**s of the **Job** can read; one that uses up its attempts fails the **Job**.
_Avoid_: job (the whole execution), step, activity, Cloud Task (a **Wake-up** is one)

**Attempt**:
One claim of a **Task** by a **Job worker**, from the claim to its outcome: succeeded, retried, failed or
timed out. It holds the **Lease**, the error and the last **Heartbeat** of that run.
_Avoid_: retry (a retry is the next **Attempt**), run

**Heartbeat**:
What a **Job worker** sends to extend an **Attempt**'s **Lease**, with an optional payload that replaces
the previous one. The next **Attempt** of the **Task** receives the last one, so a handler can resume.
_Avoid_: ping, keep-alive, checkpoint (what a handler does with one)

**Schedule**:
A named, recurring definition of **Job**s: a cron expression after a start time, never closer together
than five minutes, and the **Job spec** each **Job** is a run of. Its name is unique across the service.
It makes a new **Job** at each occurrence, numbered from 1, and never makes up for occurrences it missed.
By default it makes none while its previous **Job** is unfinished. A **Job** that runs once is created
directly with its due time and has no **Schedule**.
_Avoid_: cron job (the expression is part of a **Schedule**), timer (a **Wake-up** is held outside the database)

**Job service**:
The stateful service that owns the jobs database. It creates **Job**s, makes the **Job**s of recurring
**Schedule**s, registers a **Wake-up** before every commit that needs one, hands a **Task** to the
**Job worker** that claims it, decides at the claim whether a **Task** may start, extends its **Lease** on a heartbeat and records the outcome. It never
runs a **Task** and never calls a worker.
_Avoid_: scheduler (also avoided under **Clock**), orchestrator, queue

**Job worker**:
A service, separate from the **Job service**, that hosts the handlers of one **Namespace**. A **Wake-up**
calls it when a **Task** is due; it claims the **Task** from the **Job service**, runs the handler,
lets the handler extend the **Lease** with a **Heartbeat** and reports the outcome.
_Avoid_: runner, executor, consumer

**Namespace**:
The set of **Task** kinds one **Job worker** serves, together with the address a **Wake-up** for those
**Task**s is delivered to. A **Task** names exactly one, so one **Job** can span several.
_Avoid_: queue, topic, tenant

**Wake-up**:
The timer held outside the database that delivers a due **Task** to its **Job worker**, or fires a
**Schedule** at the **Job service**, so no process polls the database. It is registered before the
commit that makes it needed; one whose commit never happened finds nothing and does nothing. A
**Wake-up** carries no name of its own, and a second delivery of one is harmless.
_Avoid_: trigger, poll, tick, schedule (a **Schedule** says when, a **Wake-up** is how it is kept)

**Lease**:
The time a **Job worker** has to finish or heartbeat an executing **Task** before the claim is treated as
lost. A heartbeat extends it; once it has expired, the **Task**'s attempt counts as failed and its
retry limit applies. Every claim carries the attempt number, and a report from an earlier attempt is
refused.
_Avoid_: lock (a **Lock** is held on a file), timeout (the length of a Lease, not the Lease itself)

## File store vocabulary

These name what the `filestore` projects build: named files that a service reads from a store and keeps
current while it runs (ADR-0061).

**Store**:
The seam through which named files are read: a name gives its bytes and a **File version**, a conditional
read says whether it changed, and a prefix lists names. It knows nothing of what a file holds.
_Avoid_: bucket (one kind of Store), backend, repository

**File version**:
The token a **Store** gives with a file's bytes, such as an ETag, that changes when the content does and is
what a conditional read compares.
_Avoid_: revision, hash, etag (one kind of File version)

**File cache**:
What serves the files of a **Store** from memory, refreshing each on an interval and keeping its last good
copy when a refresh fails. It serves only content the **Change hook** accepted.
_Avoid_: mirror, replica, snapshot

**Change hook**:
The function a consumer registers for a file or a prefix, run on each new **File version** before the **File
cache** serves it; an error refuses that version and the previous copy stays in force.
_Avoid_: listener, callback, watcher (it can refuse), validator

**Good copy**:
The last content of a file the **Change hook** accepted, held in memory and, when asked, on local disk. A
**File cache** with none for a file it was asked to serve fails to load.
_Avoid_: cached copy, last known value

## Redaction vocabulary

These name what `commons/redaction` builds: one place that decides what in a piece of content is
sensitive and what replaces it, used by everything that logs or sends content. A word here means
what this section says, whatever another vocabulary uses it for.

**Redactor**:
The thing built from a **Redaction** that takes content (a string, a decoded value, a list of
either, or JSON bytes with a media type) and returns it with every sensitive value replaced, and
whether anything was replaced. When it cannot redact the content it says so, and the caller drops
the content rather than using it raw.
_Avoid_: scrubber, sanitiser, filter (a **Filter** is an HTTP client behaviour)

**Redaction**:
An immutable, ordered list of **Rule**s, built fluently by adding **Policy**s and single Rules. The
zero value has no Rule and redacts nothing; the application decides the Rules once and a library
never adds or removes one.

**Rule**:
A **Finder** paired with a **Strategy**. In a **Redaction** the first Rule that claims a node wins.
_Avoid_: filter, matcher

**Policy**:
A named, ordered bundle of **Rule**s for one kind of sensitive data (HTTP credentials, identity,
health, payment), added to a **Redaction** as a unit. No Policy is always on.
_Avoid_: rule set, baseline

**Finder**:
The part of a **Rule** that locates what is sensitive: a whole node by JSONPath, a field by its
normalised name at any depth, a string by a prefix, or a span by a pattern with a validator. Only
name, prefix and pattern Finders can read plain text; a JSONPath Finder finds nothing there.
_Avoid_: selector, locator, matcher

**Strategy**:
The part of a **Rule** that says what replaces what a **Finder** found: a typed marker, a full
mask, or a partial mask that keeps characters at the start and the end. Applying a Strategy to its
own output changes nothing.
_Avoid_: action

**Marker**:
The text a Strategy leaves in place of a value, `[REDACTED]` or, when the Rule has a tag,
`[REDACTED:<tag>]`.
_Avoid_: placeholder, tombstone

## Conversational vocabulary

These name what the `ai` projects build: a neutral way to use a language model, in a conversation with tool use
and prompt caching or in a one-shot **Query**, over any provider an adapter exists for (ADR-0055,
ADR-0062). The projects are `ai/core`, which holds the types every seam shares (**Model description**, the
parsing of **Model settings**, **Message**, **Content**, **Prompt**, **Usage** and the error),
`ai/conversational/core`, which holds what only a conversation has (**Request**, **Tool**, **Tool set**,
**Event**, **Accumulator** and the response), and `ai/anthropic`. The **Query** has no code.

**Model**:
One configured language model: a provider's client bound to a model id and the settings that shape how it
generates (temperature, output limit, thinking, cache retention). An adapter builds it, to converse or to
answer a **Query**; everything model-related is set there, and a **Request** carries none of it.
_Avoid_: provider (also a layer of **Configuration**), driver (a **Service** manager's adapter), engine
(an `httpclient` term), backend

**Model description**:
The id and the settings of a **Model**, without its API key, which a **Model** gives when asked and a
**Turn**'s record keeps. Two descriptions that are equal name the same way of generating (ADR-0096).
_Avoid_: model info, model metadata

**Model settings**:
The `key=value;key=value` string, or the builder it is applied to, from which an adapter builds a **Model**.
It never holds the API key.
_Avoid_: connection string in prose about the data it holds (it names no connection), config (a
**Configuration** is read from providers)

**Request**:
What one call to a **Model** carries: the system **Prompt**, the **Tool set** and the **Message**s of the
conversation so far, and nothing about the model.
_Avoid_: call, query

**Message**:
One entry of a conversation: a role, user or assistant, and an ordered list of **Content**. The system
instructions are a **Prompt**, not a role.
_Avoid_: chat message, turn (a **Turn** is the work an **Agent** does, and it appends **Message**s)

**Content**:
One typed block of a **Message**: text, a tool use, a tool result, an image or reasoning. Every kind but
reasoning can be marked cacheable.
_Avoid_: part

**Prompt**:
The ordered text blocks a caller writes for a **Model**, each marked cacheable or not: the system
instructions of a **Request**, or what a **Query** asks.
_Avoid_: system message, instructions

**Cacheable**:
A mark on a **Prompt** block, a **Tool**, or a piece of **Content** saying it belongs to the stable prefix
of a **Request**, which the provider may keep and reuse. It is not a position: the adapter chooses where the
provider's breakpoints go, and a cacheable item must follow only cacheable ones, apart from the **Tool
set**, which puts the cacheable tools first.
_Avoid_: cache hint, breakpoint (the provider's own placement), cached (what the provider reports)

**Tool**:
A named capability a **Model** may use: a description, an input type that its JSON Schema is generated
from, and the handler that runs it. A **Tool** is cacheable unless it says otherwise.
_Avoid_: function, plugin, action (a **Command** is a CLI term)

**Tool set**:
The **Tool**s of a **Request**, with unique names and the cacheable ones first. It runs the tool uses of an assistant **Message**
and returns the tool results as one user **Message**; a failing handler or an unknown **Tool** becomes an
error result the **Model** reads, not an error of the call. The loop around it belongs to the caller.
_Avoid_: toolbox, registry

**Event**:
One thing that happened in a streamed response: a **Message** began, a **Content** block began, grew or
ended, the **Message** ended with its stop reason and usage. A **Model** only streams; a whole response is
the **Events** collected.
_Avoid_: chunk, delta (one kind of **Event**), token

**Accumulator**:
What folds the **Event**s of one response into its **Message**, stop reason and usage.
_Avoid_: collector, buffer

**Usage**:
The tokens a response used: input, output, and those read from or written to the provider's cache.
_Avoid_: cost, billing

## Agent vocabulary

These name what the `ai/agent` projects build: a long-running conversation with a language model that
uses tools, held across many inputs that may be days apart, over any **Model** and any store. The one
project, `ai/agent/core`, holds the store seam, its entries and an in-memory store. The **Agent** that
runs a **Turn**, the queue and interrupt choices of a **Busy policy** and the **Compactor** are decided
(ADR-0058, ADR-0096,
`0096-the-agent-store-holds-encoded-entries-and-an-abandoned-turn-is-closed-not-resumed.md`) and
have no code.

**Agent**:
The definition of how a conversation is held: a **Model**, a **Prompt**, a **Tool set**, a store of
**Session**s and a **Busy policy** default. It holds no state of its own; everything that persists is in a
**Session**.
_Avoid_: bot, assistant, service (a **Service** is a daemon's registration)

**Session**:
The durable conversation between one party and an **Agent**, identified by a session id: the append-only
log of its **Message**s, with the record of each **Turn** that wrote them. It outlives any process.
_Avoid_: thread, chat, conversation (the whole subject of the `ai` projects), database session (a
**Direct endpoint** term)

**Input**:
What a caller hands an **Agent** to start a **Turn**: the content, the provider's id for the message it
came from, and a **Busy policy** that may override the **Agent**'s. It need not come from a person: a
timer or an event is an **Input** too.
_Avoid_: request (a **Request** goes to a **Model**), event (an **Event** is a streamed response's)

**Turn**:
Everything an **Agent** does for one **Input**: it claims the **Session**, runs **Round**s until the **Model**
stops asking for tools, commits what it appended and returns the outgoing **Message**s, then awaits the
application's **Acknowledgement** of them. A **Turn** that shares an **Input**'s provider id with an earlier
one does nothing.
_Avoid_: step, run (an eval's), job (a **Job** is scheduled work)

**Round**:
One call to the **Model** inside a **Turn**, with the execution of the tool uses it asked for. A **Turn**
has one or more.
_Avoid_: step, iteration

**Claim**:
A **Turn**'s exclusive hold on a **Session**, with an expiry, kept from its first **Round** until its
**Acknowledgement**. A later **Turn** may take over an expired **Claim**, and the earlier **Turn** can no longer
commit.
_Avoid_: lease (a **Task**'s, in **Jobs**), lock (held on a file)

**Abandoned Turn**:
A **Turn** whose **Claim** expired before it finished and whose **Input** was not redelivered before another
**Input** arrived. It is recorded as abandoned when that **Input** is admitted and never resumed; the
**Model** is told its **Input** was not answered (ADR-0096).
_Avoid_: failed Turn, orphaned Turn

**Busy policy**:
What an **Input** asks for when its **Session** already has a **Turn** that is not acknowledged: reject it,
queue it to run after that **Turn**, or interrupt that **Turn**. An interrupted **Turn** finishes the tool
uses already running, keeps them and their results, drops its unfinished output and hands the **Claim** over.
_Avoid_: concurrency mode, double-texting strategy

**Compaction**:
What keeps a long **Session** inside the **Model**'s context window without rewriting it: the most recent
**Turn**s stay word for word, the tool results older than the last few tool calls are cleared, and what is
left before them becomes one summary **Message**. It is recorded as an entry of the **Session**, with the
**Turn** it covers up to, and later **Request**s are built from it; the **Message**s it replaced stay in the log.
_Avoid_: truncation, trimming, pruning

**Compactor**:
What an **Agent** asks to make a **Compaction** when a **Session** has grown past a threshold. Its result is
the summary **Message** and the point it covers up to.
_Avoid_: summarizer (a **Summarizer** only turns text into a shorter text)

**Acknowledgement**:
What an application tells an **Agent** about the outgoing **Message**s of a **Turn**: delivered, failed, or
delivered in part with the text that reached the user. Until it arrives the **Turn** is not finished, and a
**Request** built meanwhile says that delivery was not confirmed.
_Avoid_: receipt, delivery report, ack

## Query and eval vocabulary

These name the one-shot layer of the `ai` projects and how they are scored. They are decided
(ADR-0057, `0057-every-ai-capability-is-a-group-with-a-core-and-query-is-the-typed-one-shot-layer.md`,
ADR-0059, ADR-0063) and no project implements them.

**Query**:
One call to a **Model** with a **Prompt** and no **Tool**s, whose answer is a value of a declared Go type. The
type defines the JSON Schema the provider is asked to follow, so the answer is typed or the call fails.
_Avoid_: completion, ask, structured call

**Classifier**:
What picks one label from a closed set for a subject, given an instruction: the label, a probability for each
label when it has them, an optional reason and the **Usage**. One built on a **Query** has no probabilities and
says so; a caller may add an explicit "unsure" label to it.
_Avoid_: judge (a judge is a **Classifier** used in an eval), router

**Summarizer**:
What turns a text into a shorter text, with a predefined prompt that a caller may replace.
_Avoid_: compactor (a **Compactor** also keeps recent **Turn**s and clears tool results)

**Case**:
One task an eval gives a subject, with the checks its result must pass. A **Case** belongs to a **Dataset**
and has an id and a version.
_Avoid_: test, scenario, sample

**Dataset**:
A versioned set of **Case**s. Its digest identifies its content, so two runs are only compared on the same one.
_Avoid_: suite, corpus, fixture

**Trial**:
One execution of a **Case**. A **Case** runs several, because a model's answer varies, and its pass rate is the
share of its **Trial**s that passed.
_Avoid_: attempt (a **Task**'s run in **Jobs**), run (the whole eval), iteration

**Verdict**:
A **Classifier**'s answer to one assertion of a **Trial**: the label, its confidence, its reason.
_Avoid_: grade, score (a score is a number an assertion records)

## MCP server vocabulary

Terms of the server of the Model Context Protocol in `mcp`. They are unrelated to the **Tool** of a
conversation and the **Task** of a **Job**, so each is said with "MCP" in front.

**MCP tool**:
A named capability an MCP client may call on a server: a description, an input schema the application
writes, and the handler that answers it. A **Tool** is what a **Model** uses in a conversation this
platform holds.
_Avoid_: tool alone, command

**MCP task**:
The answer to an MCP tool call whose result comes later: an identifier the client asks about until the
task has completed, failed or been cancelled. The application keeps it and decides its outcome.
_Avoid_: task alone (a **Task** is a step of a **Job**), job

**Task store**:
Where an application keeps its **MCP task**s, and the only place the server learns what became of one.
_Avoid_: queue, task registry
