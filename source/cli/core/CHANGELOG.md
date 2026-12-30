# Changelog

## v0.10.0 - 2026-12-30

### Breaking changes

- **cli/core:** run an app as a task of a host (#838) (bb99538)

### Fixes

- **cli/core:** keep the edit when config edit is interrupted and refuse a linked file (#871) (6b0ec7d)
- **cli/core:** write the stack of a panic before raising it again (#866) (9208438)
- **host:** report a failure joined with a stop request or a cancellation (#860) (550debb)

### Other changes

- **cli/core:** report the status of the services the tests host (#845) (b6147f0)
- Require go.vipengele.org/cli/spec v0.4.5
- Require go.vipengele.org/cli/state v0.1.4
- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/config v0.2.4
- Require go.vipengele.org/host v0.2.0

## v0.9.0 - 2026-12-26

### Breaking changes

- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Other changes

- **adr:** give every decision record a number of its own (#813) (c09203d)
- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/cli/spec v0.4.4
- Require go.vipengele.org/cli/state v0.1.3
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/config v0.2.3

## v0.8.0 - 2026-12-22

### Breaking changes

- **commons:** move the redaction rules, redactor and writer into commons/redaction (#504) (2de118e)

### Features

- **commons:** build redactions from finders, strategies and ordered rules (#553) (90d9919)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- name go1.27.5, the release go.work pins, in the build-info fixtures and examples (#559) (02b9167)
- Require go.vipengele.org/cli/spec v0.4.3
- Require go.vipengele.org/commons v0.6.0

## v0.7.1 - 2026-12-22

### Breaking changes

- **commons:** move the redaction rules, redactor and writer into commons/redaction (#504) (2de118e)

### Features

- **commons:** build redactions from finders, strategies and ordered rules (#553) (90d9919)

### Other changes

- name go1.27.5, the release go.work pins, in the build-info fixtures and examples (#559) (02b9167)
- Require go.vipengele.org/cli/spec v0.4.3
- Require go.vipengele.org/commons v0.6.0

## v0.7.0 - 2026-12-19

### Breaking changes

- **logging:** take a context on every log call and write the execution context into every record (#484) (ff2bb17)

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/cli/spec v0.4.2
- Require go.vipengele.org/cli/state v0.1.2
- Require go.vipengele.org/commons v0.5.0
- Require go.vipengele.org/config v0.2.2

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
