# Changelog

## v0.8.0 - 2026-12-30

### Features

- add the native app sign-in and the macOS keychain projects (#886) (7b867ae)

### Other changes

- **commons:** run the slowest redaction tests in parallel (#856) (7a32b0f)
- **commons:** point raw output at a redacting writer of its own (#841) (ef7fac6)

## v0.7.0 - 2026-12-26

### Breaking changes

- **commons:** a principal answers whether it has a claim (#814) (44384a7)
- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Features

- **host:** own configuration, logging and the root context (#611) (14842a5)
- **httpclient:** log every request through the redacting logger (#600) (fa0dc94)
- **commons:** redact content by media type (#588) (506ccbf)
- **commons:** apply path rules in the redacting logger (#585) (7718162)

### Other changes

- **adr:** give every decision record a number of its own (#813) (c09203d)
- align the documentation with the code and the decisions in force (#811) (7713aec)
- **adr:** an openapi document drives an http server and a principal answers for its claims (#616) (4388cbd)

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
