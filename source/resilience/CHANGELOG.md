# Changelog

## v0.3.4 - 2026-12-30

### Fixes

- **resilience:** ignore refusals and refuse a breaker that never opens (#862) (6282605)
- **resilience:** keep time windows valid before the Unix epoch (#846) (f408d36)

### Other changes

- Require go.vipengele.org/commons v0.8.0

## v0.3.3 - 2026-12-26

### Other changes

- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/commons v0.7.0

## v0.3.2 - 2026-12-22

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- Require go.vipengele.org/commons v0.6.0

## v0.3.1 - 2026-12-19

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/commons v0.5.0

## v0.3.0 - 2026-12-19

### Breaking changes

- **logging:** add the redacting logger to commons and take it in every library (#434) (154ce8d)

### Other changes

- Require go.vipengele.org/commons v0.4.0

## v0.2.0 - 2026-12-16

### Features

- **httpclient:** add the resilience filters and the policy-set options (#412) (021c463)

### Fixes

- build every project with go 1.27.5 (#355) (4cb4f96)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- Require go.vipengele.org/commons v0.3.0
