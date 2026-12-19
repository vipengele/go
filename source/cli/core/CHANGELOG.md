# Changelog

## v0.6.0 - 2026-12-19

### Breaking changes

- **logging:** add the redacting logger to commons and take it in every library (#434) (154ce8d)

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)
- **cli:** start the root execution context in cli/core and daemon (#475) (6a09bef)

### Other changes

- Require go.vipengele.org/cli/spec v0.4.1
- Require go.vipengele.org/commons v0.4.0

## v0.5.0 - 2026-12-16

### Breaking changes

- **commons:** add envelope and remove cli/spec.WriteJSON (#376) (ee16ccb)

### Fixes

- build every project with go 1.27.5 (#355) (4cb4f96)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- Require go.vipengele.org/cli/spec v0.4.0
- Require go.vipengele.org/cli/state v0.1.1
- Require go.vipengele.org/commons v0.3.0
- Require go.vipengele.org/config v0.2.1
