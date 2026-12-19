# Changelog

## v0.5.0 - 2026-12-19

### Breaking changes

- **logging:** take a context on every log call and write the execution context into every record (#484) (ff2bb17)

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)

## v0.4.0 - 2026-12-19

### Breaking changes

- **logging:** add the redacting logger to commons and take it in every library (#434) (154ce8d)

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)
- **commons:** add execctx, an execution context hierarchy carried in the context (#474) (c2e2aec)

## v0.3.0 - 2026-12-16

### Breaking changes

- **commons:** add envelope and remove cli/spec.WriteJSON (#376) (ee16ccb)

### Fixes

- build every project with go 1.27.5 (#355) (4cb4f96)
