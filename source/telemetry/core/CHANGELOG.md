# Changelog

## v0.2.1 - 2026-12-30

### Other changes

- Require go.vipengele.org/commons v0.8.0

## v0.2.0 - 2026-12-26

### Breaking changes

- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Other changes

- Require go.vipengele.org/commons v0.7.0

## v0.1.0 - 2026-12-22

### Features

- **telemetry:** wire the HTTP client to telemetry through a nested adapter module (#572) (f2fda0c)
- **telemetry/core:** add a span start/end form that carries the execution context (#571) (2399fb6)
- **telemetry:** wire the HTTP server to telemetry through a nested adapter module (#565) (e62ae6e)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- Require go.vipengele.org/commons v0.6.0

## v0.0.2 - 2026-12-19

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)

## v0.0.1 - 2026-12-19

### Features

- **telemetry:** add the telemetry core project with configuration, providers and the span helper (#452) (312e348)

### Other changes

- **deps:** bump google.golang.org/grpc from 1.85.1 to 1.86.0 in /source/telemetry/core (#480) (c0d5ab7)
- **deps:** bump google.golang.org/grpc from 1.85.0 to 1.85.1 in /source/telemetry/core (#464) (f53d57c)
