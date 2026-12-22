# Changelog

## v0.6.0 - 2026-12-22

### Breaking changes

- **httpserver:** authenticators return the principal they authenticated (#555) (8566f0c)
- **commons:** move the redaction rules, redactor and writer into commons/redaction (#504) (2de118e)

### Features

- **commons:** redact JSON by path in bytes and in decoded values (#576) (afcfae9)
- **commons:** add the mask and partial redaction strategies (#573) (bf2a867)
- **commons:** build redactions from finders, strategies and ordered rules (#553) (90d9919)
- **commons:** add securityctx and write it into every log record (#551) (c99273b)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)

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
