# Changelog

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
