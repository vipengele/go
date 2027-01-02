# Threat model

Read this before writing, reviewing or triaging code that touches access, secrets, personal data,
logging, untrusted input or network exposure. To report a vulnerability, see
[SECURITY.md](../SECURITY.md).

Paths are under `source/` unless they start with `.github/` or `docs/`. Decisions are in [adr/](adr/).

## What this is and where it runs

These are Go libraries. Nothing here is deployed: the code runs inside the command-line tools, daemons
and services that import it, with their privileges and their configuration. The repository also publishes
`.github/workflows/release-tool.yml`, the reusable workflow that builds and signs the releases of tools
built on `update`.

A library opens a port, sends a request or starts a process only when the application asks it to:
`httpserver`, which a daemon serves HTTP through, listens, and `oauth` listens on a free port of
127.0.0.1 while a sign-in is in progress; `httpclient`, `github`, `update`, `filestore/s3`, `postgres`,
`oauth`, `ai/anthropic` and `telemetry/core` connect out; `keychain` (which runs `/usr/bin/security`,
ADR-0102), `daemon/service`, `update`, `cli/spec` and `cli/core` start processes.

## What we protect

1. What an application runs: the binary `update` installs, and the module versions tagged here.
2. A tool's minisign signing key, while `release-tool.yml` holds it (ADR-0089).
3. The credentials an application hands to a library: GitHub tokens, GitHub App private keys, bearer
   tokens, OAuth client secrets, S3 keys, database URLs, provider API keys and collector headers. With
   them, the JWTs and installation tokens `github/app` makes from an App's key, the access, refresh and
   ID tokens `oauth` obtains, and the secrets an application stores through `keychain`.
4. Who a request runs as: the Principal in the security context (ADR-0095).
5. The personal data and secrets that pass through log records, spans and captured bodies.

## Who is trusted

- **The application that imports a library**, with everything it passes in and all code in its process.
  The platform does not defend against in-process code (ADR-0095).
- **The author of a tool built on `update`**, who alone chooses the trusted keys or `AllowUnsigned`, in
  code (ADRs 0024 and 0026).
- **The person who runs an install script**, for their own machine (ADR-0026).
- **The operator** who runs or configures the software, and what they put in its environment and
  configuration files. The operator cannot replace a trusted key.
- **The maintainers of this repository.**

Pull request content, forks, issue text and anything fetched from the network are not trusted. Neither are
other user accounts on the same machine: they must not be able to read a secret or replace state, a lock or
an update file.

Trust in a party does not extend to the content of a change under review. That is untrusted whoever
wrote it.

## Untrusted input

| Input | Enters at | Before it is used |
|---|---|---|
| A release's checksums file | `update` | its minisign signature verifies against a key compiled into the tool, before the file is parsed; only `AllowUnsigned` skips this (ADRs 0024 and 0026) |
| A release archive, even with a matching digest | `update/extract.go` | the format comes from the `Config`, never from the bytes; one unsafe entry rejects the whole archive; the decompressed size is bounded (ADR-0078) |
| An HTTP request | `httpserver` | the fixed chain: host and origin checks, then authentication, then the body limit (ADR-0084) |
| A request path that skips authentication | `httpserver/auth.go` | with listed paths, only a canonical path can match, so no escape or `..` reaches a protected handler (ADR-0084); a handler whose `ServerConfigurer` returns an `Unauthenticated` predicate decides alone, on the path as sent, and has to match exactly as it routes (ADR-0067) |
| `X-Correlation-Id`, `X-Upstream-Id`, `X-Upstream-Service` and `X-Request-Id` | `httpserver/requestid.go` | well-formed values only, and only as labels: they never decide access (ADRs 0056 and 0064) |
| A redirect | `httpclient`, `update/githubauth.go`, `github/internal/rest/redirect.go` | credentials are removed when it leaves the authority; the GitHub token is sent to the API host only (ADR-0085). A caller's own redirect rule in `httpclient` (`NewEngineWithRedirects`, or a `NewClientEngine` client's `CheckRedirect`) replaces the default one whole, its removal of credentials included, unless that rule ends by calling `RedirectPolicy.CheckRedirect`. `github` refuses a redirect off the origin (scheme, host and port) of the request, a caller's own `http.Client` included, and follows none that changes the method; the library sends its `Token`, an App's JWT and an installation token to the API origin alone, and a caller's own `Credential` is bound by contract to do the same. A `github` `Download` is the exception: it sends no credential and follows redirects to other hosts, refusing one from https to http. A download and a web page go to hosts other than the API's through the Transport of a `WithHTTPClient` client, which must add no credential |
| A request to the sign-in's listener, from any program or web page on the machine | `oauth/callback.go` | only a `GET` of `/callback` that holds the random state of this sign-in counts, compared in constant time; any other is refused and the listener goes on waiting, so it can neither end the sign-in nor slip in a code. There is no `Host` check, since a page that rebinds a name does not know the state. A program that has read the authorization URL does know it, which is an accepted risk below. One callback counts, and the listener is closed when the sign-in ends. No page repeats anything of the request, and an error code is kept only when RFC 6749 defines it. PKCE is always on, so a stolen code cannot be redeemed without the verifier |
| An answer of a token or revocation endpoint | `oauth/endpoint.go` | the body is capped at 1 MiB; an access or ID token holding a space or control character, a type other than Bearer or a bad lifetime is refused; an error quotes nothing of it, and an error code is kept only when it is a known one. The default Transport follows no redirect and the form cannot be replayed on a 307 or 308; a `WithTransport` Transport must not log bodies or follow a redirect to another host. An ID token is not verified: the server that receives it verifies it, and a program decides nothing on its claims before that |
| A service, account, secret or keychain path that goes into a `security` command | `keychain/keychain.go` | the secret is base64 on standard input; the service, account and path are bounded in length and hold no control character, double quote or backslash, so none can add a command (ADR-0102) |
| A response body | `httpclient`, `github`, `update`, `ai/anthropic` | its size is capped; `httpclient` leaves the body to the caller in `RoundTrip`, so an adapter that uses it sets its own cap, as `ai/anthropic` does; `github` caps a success body at 32 MiB unless `WithMaxResponseBytes` sets another cap, and reads at most 64 KiB of an error body; a `Download` is capped by the `MaxBytes` the caller has to give |
| A file name from a bucket | `filestore/disk.go` | the disk copy is named by a hash, so the name never becomes a path (ADR-0061) |
| Names and values in a service definition | `daemon/service` | validated, then escaped for systemd or launchd; programs start from an argument list, never a shell |
| Values rendered into an install script or a GoReleaser config | `update/installscript`, `update/goreleaser` | quoted for the target language, in one replacement pass |
| Pull requests to this repository, forks included | `.github/workflows` | a job that runs their code holds `contents: read`; `release-tool.yml` signs in `build` and publishes in `publish`, which runs no code of the tool (ADR-0089) |

## Logs, errors and telemetry

| Data | In logs and telemetry |
|---|---|
| Opaque internal IDs | allowed |
| Request URLs, query included | allowed: they carry nothing private, as said below. Exceptions: the signed URL a download is redirected to, and the URLs of an OAuth sign-in |
| Credentials, session tokens, reset tokens | never |
| Contact details, email addresses included | never |
| Whole request or user objects | only when redacted |
| IP addresses | allowed in server logs and audit records |

- **We assume, and trust, that the URL of a request carries no private information**: no credential, no
  token and no personal data in its userinfo, path, query or fragment. So a URL is logged, named in an
  error, served on `/status` and exported in a span as it is, and no library strips, masks or withholds
  any part of it, except the signed URL a download is redirected to. Whoever puts private data in a URL
  has the defect, and the fix is to send that data in a header or a body. A URL that shows up in a log,
  an error or a span is not a finding, except that signed URL and the URLs of an OAuth sign-in.
- The protocol puts private values in the URLs of an OAuth sign-in: the authorization URL carries the
  state and the PKCE challenge, and the callback URL the state and the authorization code. `oauth`
  gives the authorization URL to the application's function that opens the browser. When that function
  passes it to a command, other accounts can read it in the process list, an accepted risk below. Calling
  an API of the operating system instead keeps it out only where the system hands the URL to the browser
  without a command line, as macOS does; on Linux the desktop can itself start the browser with the URL as
  an argument, so calling an API does not avoid the exposure there. The URL also carries every `Config.AuthParams` value
  and any query of `AuthorizationURL`, so neither holds anything private, such as an email address in
  `login_hint` or a token in `id_token_hint`. `oauth` writes no log record, puts none of the state or the code in an error, and
  discards its listener's server log. The pages its listener sends carry `Cache-Control: no-store` and
  `Referrer-Policy: no-referrer`. The error of the application's function that opens the browser is
  wrapped as it is, so that function must not quote the URL in it.
- That covers the URLs of HTTP requests, sent and received. A connection string, such as a database URL or
  a telemetry collector's endpoint, holds a credential by design and stays a secret. So does the signed URL
  GitHub redirects a download to: `github`'s `Download` writes no log record, and its errors name each URL
  without its query, fragment and userinfo. `update`'s download errors name the asset URL, not the
  redirected one, except that a refusal by the caller's `CheckRedirect` can name the host and path
  redirected to, never userinfo, a query or a fragment. `update` drops the userinfo of a redirect's target
  and sends it no `Referer`.
- **Library code never logs what the table forbids. The application's redaction rules cover what the
  application passes in.**
- **A function that takes an ID assumes it is opaque**, so the ID may be logged. Passing an email address, a
  name or another contact detail as an ID is the caller's error.
- **An error must never quote the value of a setting marked secret.**
- **The application decides what is redacted, once**, in the `Redaction` it builds its logger with.
  A library never adds or removes a rule (ADR-0051).
- A library that logs takes the Redacting logger of `commons/logging`, never a `*slog.Logger`
  (ADR-0051). `postgres` requires no sibling, takes a `*slog.Logger` and discards without one (ADR-0050).
- Redaction is the backstop, not permission: an execution context property holds no secret or personal
  data (ADR-0056), and a Principal ID is an opaque identifier, not a name or an email (ADR-0095).
- Credentials are options or come from the environment, never a field of a `Config`, a record or an
  error: `filestore/s3` (ADR-0061), `telemetry/core` (ADR-0052), `oauth`'s client secret. `postgres` errors name the role, never the
  URL (ADR-0050).
- An `ai` error carries no prompt or response text (ADR-0055).
- A credential never travels in a daemon's status URL (ADR-0092).
- `oauth`'s `Client`, `Source` and `Tokens` format as a placeholder, and `Tokens` logs as one through
  `log/slog`. Encoding `Tokens` writes a placeholder, so a program that stores a token reads its field
  and does not persist the struct as JSON. No `oauth` error holds a token, a code, a verifier, a state
  or the client secret.
- A `keychain` error names the service, and never the secret, the account or anything `security`
  printed. `Get` and `Delete` pass the service and the account as process arguments, which other
  accounts can see, so neither holds anything private, such as an email address: an application uses an
  opaque name (ADR-0102).
- A service definition holds no secret in its environment: every account on the machine can read the file
  (`daemon/service`).
- Content a redactor cannot judge is refused, not passed on (ADR-0054).
- A span carries error text only when the application gives the adapter a `Redaction`; without it, the
  error's type alone (`httpserver/telemetry`, `httpclient/telemetry`, `daemon/telemetry`).

## Mechanisms to reuse

- **Redaction**: `commons/redaction` holds every rule on what is sensitive; `commons/logging` applies it
  to records (ADR-0054).
- **Identity**: `commons/securityctx`. Only code that has just authenticated a caller calls `Establish`; a
  context with no security context grants nothing (ADR-0095).
- **Serving HTTP**: `httpserver.New`, whose middleware order cannot be changed (ADR-0084).
- **Calling out**: `httpclient`, for the redirect policy and the size caps.
- **GitHub credentials** (ADR-0101):
  - A token or JWT the library sends reaches the API origin alone, through the Filter of `github/internal/rest/bearer.go`.
    An installation token is held in memory by `httpclient.OAuth2`, bound to that origin
    (`github/app/installation.go`). `Installation.Token` hands a newly exchanged token and its expiry to the
    caller, as a `github.Token`; where it goes from there is the caller's to answer for. A rejected
    credential is never followed by an anonymous request.
  - A client with a credential is refused on an `http` API URL, unless the host is `localhost` or a loopback
    IP address (`github/internal/rest/client.go`).
  - An App's private key is held in memory, parsed, and signs a JWT for each request the App sends as
    itself (`github/app/app.go`, `github/app/jwt.go`). `github/app` reads no file and no environment
    variable, and an error about a key quotes none of it.
  - `Token`, `App` and `Installation` format and marshal as a placeholder (`github/credential.go`, which
    names the cases where a `Token` is written all the same; `github/app/app.go`).
  - `github` never imports `github/app`, so an import graph proves that a package cannot reach the key:
    `depguard` in `github/.golangci.yml` and `github/deps_test.go`.
  - Narrowing an installation token never silently widens it: an empty list of repositories or map of
    permissions is refused, not sent as everything the installation has (`github/app/installation.go`).
- **Signing a person in**: `oauth`, the authorization code grant with PKCE on 127.0.0.1.
- **Storing a secret on macOS**: `keychain` (ADR-0102). It keeps the secret from other accounts, not
  from the user's other programs.
- **Files**: `cli/state` writes atomically with mode 0600; `cli/spec/paths` creates directories with 0700.
- **Signatures**: `update/internal/minisign`.

## Accepted risks

| Risk | Why it is accepted | Holds as long as |
|---|---|---|
| A tool may ship unsigned releases, checked by digest alone | the author states it in code (ADR-0026) | `AllowUnsigned` is set in the `Config`, never by a flag, a variable or a file |
| An install script proceeds without checking the signature when the user says so | it is their machine and they chose the script (ADR-0026) | it asks or needs `<PREFIX>_ALLOW_UNSIGNED=1`, and never adds a trusted key |
| An install that trusts a compromised signing key accepts its releases until it updates | a compiled-in key list cannot be revoked faster than the tool updates (ADR-0024) | a release signed by the successor key drops the compromised one |
| The watermark does not stop a downgrade by someone who can write the state directory | it guards against mistakes and stale updates (ADR-0027) | nothing relies on it as a security control |
| An account that controls an unprivileged service can mark a confirmed update pending again while its backup is on disk, and an operator who then runs `update-rollback` brings the build before it back | the account can also keep an update from ever being confirmed, so a record of root's own would not prevent it (ADR-0100) | the command puts back only `<ServiceBinary>.old`, takes no path from the record, and runs only on an operator's word |
| Any program the user runs can read a secret `keychain` stored, with no prompt | the item is created by `/usr/bin/security`, so an application without an Apple team still reads it after an update; the Keychain API needs cgo and ties the item to one build (ADR-0102) | the secret is kept from other accounts and is never a process argument, and the package documentation says who can read it |
| On a machine shared with other accounts, one that reads the authorization URL of an `oauth` sign-in in the process list and reaches the callback first can sign the person in to an account of its own, or end the sign-in | the expected use is a machine of one person, and hiding the URL from an opener that runs a command takes a private file the browser has to be able to read, with a page directory setting and per-platform permissions, a cost out of proportion to that use | PKCE keeps the person's own code from being redeemed without the verifier, which is never in the URL; a request without the state is refused; the listener is on 127.0.0.1 only and closes when the sign-in ends; and the package documentation states the risk, and that an opener using an API of the operating system avoids it only where the system hands the URL to the browser without a command line, as macOS does, not where the desktop starts the browser with the URL as an argument, as Linux can |
| A tool's signing key is a stored secret | minisign has no keyless mode (ADR-0024) | it is a secret of a protected environment, read only by the `build` job, which runs under `contents: read` (ADR-0089) |
| A server reachable beyond loopback without TLS only logs a warning | it may sit behind a proxy that ends TLS (ADR-0084) | the warning stays |
| Comparing a bearer token reveals the length of the expected one | the length is configuration, not a secret (ADR-0084) | the comparison reveals no content |
| Correlation headers and the service name go to every host called, and across redirects | a third party's records can then be joined to ours (ADRs 0056 and 0064) | they are labels and carry no secret |
| A library given no logger writes through the process's default logger, unredacted unless that one redacts | only the application knows what is secret (ADR-0051) | a logger the application passes always applies its rules |
| `daemon`'s status commands print the answering host's text as it comes | the application owns the client and its redirect policy (ADR-0092) | no credential is in the URL |
| A connection to Postgres, an S3-compatible store or a telemetry collector may be configured to run unencrypted | whoever configures it chooses, and a local server often has no TLS | the package documentation says so, and no library turns encryption off by itself |
| The owner's own tools, `gt` and `toleo`, run at moving versions in CI | they have the same owner as this repository | that stays so, and every third-party action or download is pinned |
| Dependabot minor and patch updates merge without a person reading them | the delay gives a bad release time to be found | the waiting period and the passing checks stay, and a major update needs a person |
| Once added, a dependency is trusted in every job, its install scripts included, even where a job publishes or signs | adding a dependency means vetting it | it was vetted when it was added |

## Secrets and releases

- **A stored secret is used only through a GitHub environment that is protected to the `main` branch.** The
  token GitHub issues to each job is not a stored secret.
- **A release is made by toleo**, when the release pull request merges to `main`. A pushed tag triggers no release.

## Out of scope

- Code running in the application's own process (ADR-0095).
- Anything running as the same user account as the application, or as an administrator of the machine.

## Judging a finding

1. Does the attacker it needs already hold a trusted position above, without going through a change
   under review? Then it is a correctness bug at most, not a vulnerability.
2. Does untrusted input reach something it can harm, without the handling stated above? Then it is a
   vulnerability.
3. Is its whole harm an accepted risk, under the stated condition? Then it is settled.
4. Is it not covered here? Say so, and judge it on its own.
