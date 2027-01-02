# Changelog

## v0.8.1 - 2027-01-02

### Other changes

- **daemon:** dial a fixed unused port for the unreachable daemon (#892) (769e054)

## v0.8.0 - 2026-12-30

### Breaking changes

- **daemon:** restore an update that a service without write access cannot roll back (#852) (908fc76)
- **host:** have a service report its status (#842) (74c4b1a)

### Features

- add the native app sign-in and the macOS keychain projects (#886) (7b867ae)

### Fixes

- **host:** report a failure joined with a stop request or a cancellation (#860) (550debb)
- **update:** keep root from reading the state another account owns (#850) (7144703)
- **daemon:** let a system service update its own binary under systemd's sandbox (#844) (518c793)
- **daemon:** wait out a launchd unload that is still in progress (#840) (45a36e3)
- **update:** keep root from writing state in a user's directory (#835) (b0aa0b2)

### Other changes

- Require go.vipengele.org/cli/spec v0.4.5
- Require go.vipengele.org/cli/state v0.1.4
- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/config v0.2.4
- Require go.vipengele.org/host v0.2.0
- Require go.vipengele.org/httpserver v0.4.1
- Require go.vipengele.org/update v0.3.0

## v0.7.0 - 2026-12-26

### Breaking changes

- **daemon:** run daemons as groups of a host (#828) (5062681)
- **commons:** follow an operation across services with one correlation id (#599) (968cd08)

### Features

- **daemon:** offer process concerns as companions of a host (#818) (69438ea)

### Fixes

- **daemon:** keep an update root records readable by the service's account (#832) (2fef67c)
- **daemon:** wait longer after each rollback before reinstalling the release (#827) (93fabd9)

### Other changes

- **adr:** give every decision record a number of its own (#813) (c09203d)
- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/cli/spec v0.4.4
- Require go.vipengele.org/cli/state v0.1.3
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/config v0.2.3
- Require go.vipengele.org/filelock v0.1.3
- Require go.vipengele.org/host v0.1.0
- Require go.vipengele.org/httpserver v0.4.0
- Require go.vipengele.org/update v0.2.6

## v0.6.0 - 2026-12-22

### Breaking changes

- **telemetry:** move the daemon adapter to daemon/telemetry as a nested module (#552) (6ff94b7)

### Features

- **telemetry:** wire the daemon to telemetry through an observer and the daemon adapter (#501) (1feac66)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- Require go.vipengele.org/cli/spec v0.4.3
- Require go.vipengele.org/commons v0.6.0
- Require go.vipengele.org/httpserver v0.3.0
- Require go.vipengele.org/update v0.2.5

## v0.5.0 - 2026-12-19

### Breaking changes

- **logging:** take a context on every log call and write the execution context into every record (#484) (ff2bb17)

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/cli/spec v0.4.2
- Require go.vipengele.org/cli/state v0.1.2
- Require go.vipengele.org/commons v0.5.0
- Require go.vipengele.org/filelock v0.1.2
- Require go.vipengele.org/httpserver v0.2.0
- Require go.vipengele.org/update v0.2.4

## v0.4.0 - 2026-12-19

### Breaking changes

- **logging:** add the redacting logger to commons and take it in every library (#434) (154ce8d)

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)
- **cli:** start the root execution context in cli/core and daemon (#475) (6a09bef)

### Other changes

- Require go.vipengele.org/cli/spec v0.4.1
- Require go.vipengele.org/commons v0.4.0
- Require go.vipengele.org/httpserver v0.1.0
- Require go.vipengele.org/update v0.2.3

## v0.3.0 - 2026-12-16

### Breaking changes

- **httpserver:** move the health model from daemon (#419) (ad748fb)
- **commons:** add envelope and remove cli/spec.WriteJSON (#376) (ee16ccb)

### Features

- **httpserver:** serve until the context ends and let the daemon runner wrap it (#418) (cd5c0aa)
- **httpserver:** add the project with the server kit moved out of daemon (#388) (f11c409)

### Fixes

- **daemon:** require golang.org/x/crypto v0.60.0 as update does (#432) (ddd3dd4)
- build every project with go 1.27.5 (#355) (4cb4f96)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- **adr:** record that a daemon status URL carries no secret (#383) (4233410)
- **deps:** bump go.vipengele.org/update from 0.2.0 to 0.2.1 in /source/daemon (#357) (d6228ac)
- **deps:** bump golang.org/x/sys from 0.50.0 to 0.51.0 in /source/daemon (#341) (999870c)
- **deps:** bump go.vipengele.org/update from 0.1.0 to 0.2.0 in /source/daemon (#271) (2ae499a)
- Require go.vipengele.org/cli/spec v0.4.0
- Require go.vipengele.org/cli/state v0.1.1
- Require go.vipengele.org/commons v0.3.0
- Require go.vipengele.org/filelock v0.1.1
- Require go.vipengele.org/httpserver v0.0.1
- Require go.vipengele.org/update v0.2.2
