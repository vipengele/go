# Changelog

## v0.3.0 - 2026-12-30

### Features

- **github:** read releases and download their assets (#880) (c42019c)

### Fixes

- **update:** keep root from reading the state another account owns (#850) (7144703)
- **update:** keep the executable's owner and group across an install (#847) (ca53614)
- **daemon:** let a system service update its own binary under systemd's sandbox (#844) (518c793)
- **update:** keep root from writing state in a user's directory (#835) (b0aa0b2)

### Other changes

- Require go.vipengele.org/cli/spec v0.4.5
- Require go.vipengele.org/cli/state v0.1.4
- Require go.vipengele.org/commons v0.8.0

## v0.2.6 - 2026-12-26

### Other changes

- **deps:** bump golang.org/x/crypto from 0.61.0 to 0.62.0 in /source/update (#605) (97580e6)
- **adr:** give every decision record a number of its own (#813) (c09203d)
- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/cli/spec v0.4.4
- Require go.vipengele.org/cli/state v0.1.3
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/filelock v0.1.3

## v0.2.5 - 2026-12-22

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- name go1.27.5, the release go.work pins, in the build-info fixtures and examples (#559) (02b9167)
- Require go.vipengele.org/cli/spec v0.4.3
- Require go.vipengele.org/commons v0.6.0

## v0.2.4 - 2026-12-19

### Other changes

- **lint:** enable forbidigo and noctx (#494) (e4a3255)
- Require go.vipengele.org/cli/spec v0.4.2
- Require go.vipengele.org/cli/state v0.1.2
- Require go.vipengele.org/commons v0.5.0
- Require go.vipengele.org/filelock v0.1.2

## v0.2.3 - 2026-12-19

### Other changes

- **deps:** bump golang.org/x/crypto from 0.60.0 to 0.61.0 in /source/update (#460) (09c43de)
- **deps:** bump golang.org/x/mod from 0.43.0 to 0.44.0 in /source/update (#459) (d9a9203)
- Require go.vipengele.org/cli/spec v0.4.1
- Require go.vipengele.org/commons v0.4.0

## v0.2.2 - 2026-12-16

### Fixes

- build every project with go 1.27.5 (#355) (4cb4f96)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- **deps:** bump golang.org/x/sys from 0.50.0 to 0.51.0 in /source/update (#343) (284795e)
- **deps:** bump golang.org/x/crypto from 0.59.0 to 0.60.0 in /source/update (#338) (ab0df0a)
- **deps:** bump go.vipengele.org/commons from 0.1.0 to 0.2.0 in /source/update (#274) (be24934)
- Require go.vipengele.org/cli/spec v0.4.0
- Require go.vipengele.org/cli/state v0.1.1
- Require go.vipengele.org/commons v0.3.0
- Require go.vipengele.org/filelock v0.1.1
