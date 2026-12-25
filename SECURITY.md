# Security policy

## Supported versions

Only the latest release of each project gets security fixes.

## Reporting a vulnerability

Please do not open a public issue, discussion or pull request for a vulnerability.

Report it privately through GitHub: open the
[Security tab](https://github.com/vipengele/go/security/advisories/new) and choose
**Report a vulnerability**. Include:

- the project and version you tested, such as `go.vipengele.org/httpserver v0.3.0`, or the commit
- the steps to reproduce it, or a proof of concept
- what an attacker gains, and what access they need to begin with

## What counts

The [threat model](docs/THREAT_MODEL.md) says who and what these libraries trust, and which risks they
accept. Please check a report against it first.
