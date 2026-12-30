# Changelog

## v0.5.0 - 2026-12-30

### Features

- **httpclient:** let a caller classify what is retried, and never resend a refused redirect (#859) (14152ca)

### Fixes

- **httpclient:** send the valid token while its replacement is obtained (#864) (35983be)
- **httpclient:** bound upgraded connections and keep trailers under a timeout policy (#863) (c72163c)

### Other changes

- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/resilience v0.3.4

## v0.4.0 - 2026-12-26

### Breaking changes

- **daemon:** run daemons as groups of a host (#828) (5062681)
- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Features

- **httpclient:** log every request through the redacting logger (#600) (fa0dc94)
- **filestore/s3:** add an S3-compatible store signed with SigV4 (#586) (eb33c6c)

### Other changes

- **adr:** give every decision record a number of its own (#813) (c09203d)
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/resilience v0.3.3

## v0.3.0 - 2026-12-22

### Features

- **telemetry:** wire the HTTP client to telemetry through a nested adapter module (#572) (f2fda0c)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- Require go.vipengele.org/commons v0.6.0
- Require go.vipengele.org/resilience v0.3.2

## v0.2.1 - 2026-12-19

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/commons v0.5.0
- Require go.vipengele.org/resilience v0.3.1

## v0.2.0 - 2026-12-19

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)
- **httpclient:** add RoundTrip to send a built request through the client (#465) (6bdb132)

### Other changes

- Require go.vipengele.org/commons v0.4.0
- Require go.vipengele.org/resilience v0.3.0

## v0.1.0 - 2026-12-16

### Features

- **httpclient:** add the oauth2 filter with a client-credentials token source (#417) (30435f8)
- **httpclient:** add the resilience filters and the policy-set options (#412) (021c463)
- **httpclient:** add the fluent client, terminals and typed status errors (#365) (e845f1f)
- **httpclient:** scaffold the project with the transport seam and the filter chain (#361) (0554a36)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- Require go.vipengele.org/commons v0.3.0
- Require go.vipengele.org/resilience v0.2.0
