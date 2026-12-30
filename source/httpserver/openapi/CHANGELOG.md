# Changelog

## v0.2.0 - 2026-12-30

### Breaking changes

- **httpserver/openapi:** bound what a request can cost and refuse encoded bodies (#882) (1cb55af)

### Fixes

- **httpserver:** answer the error when a hijack or flush sent nothing (#865) (0fa25d6)

### Other changes

- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/config v0.2.4
- Require go.vipengele.org/host v0.2.0
- Require go.vipengele.org/httpserver v0.4.1

## v0.1.0 - 2026-12-26

### Features

- **httpserver/openapi:** serve mock answers from files of cases (#834) (9ae3f9b)
- **httpserver/openapi:** serve the operations of openapi documents (#824) (ef9807d)

### Other changes

- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/httpserver v0.4.0
