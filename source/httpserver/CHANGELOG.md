# Changelog

## v0.4.1 - 2026-12-30

### Fixes

- **httpserver:** answer the error when a hijack or flush sent nothing (#865) (0fa25d6)

### Other changes

- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/config v0.2.4
- Require go.vipengele.org/host v0.2.0

## v0.4.0 - 2026-12-26

### Breaking changes

- **daemon:** run daemons as groups of a host (#828) (5062681)
- **commons:** a principal answers whether it has a claim (#814) (44384a7)
- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Features

- **httpserver/openapi:** serve the operations of openapi documents (#824) (ef9807d)
- **httpserver:** let a handler configure the server that serves it (#823) (7ba639d)
- **httpserver:** attach a server to a host (#812) (df4c1ca)

### Fixes

- **httpserver/health:** share a check's run so a dropped probe fails no other caller (#810) (78114cc)

### Other changes

- **adr:** give every decision record a number of its own (#813) (c09203d)
- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/config v0.2.3
- Require go.vipengele.org/host v0.1.0

## v0.3.0 - 2026-12-22

### Breaking changes

- **httpserver:** authenticators return the principal they authenticated (#555) (8566f0c)

### Features

- **telemetry:** wire the HTTP server to telemetry through a nested adapter module (#565) (e62ae6e)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- Require go.vipengele.org/commons v0.6.0

## v0.2.0 - 2026-12-19

### Breaking changes

- **logging:** take a context on every log call and write the execution context into every record (#484) (ff2bb17)

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/commons v0.5.0

## v0.1.0 - 2026-12-19

### Breaking changes

- **logging:** add the redacting logger to commons and take it in every library (#434) (154ce8d)

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)

### Other changes

- Require go.vipengele.org/commons v0.4.0

## v0.0.1 - 2026-12-16

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- Require go.vipengele.org/commons v0.3.0
