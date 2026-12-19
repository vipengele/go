# Changelog

## v0.2.0 - 2026-12-19

### Features

- **http:** carry the execution context ID and service name from httpclient to httpserver (#478) (0c23f38)
- **httpclient:** add RoundTrip to send a built request through the client (#465) (6bdb132)

### Other changes

- Require go.vipengele.org/commons v0.4.0
- Require go.vipengele.org/resilience v0.3.0

## v0.1.0 - 2026-12-16

### Features

- **httpclient:** add the oauth2 filter with a client-credentials token source (#417) (30435f8)
- **httpclient:** add the resilience filters and the policy-set options (#412) (021c463)
- **httpclient:** add the fluent client, terminals and typed status errors (#365) (e845f1f)
- **httpclient:** scaffold the project with the transport seam and the filter chain (#361) (0554a36)

### Other changes

- **release:** release the projects with toleo (#420) (3750123)
- Require go.vipengele.org/commons v0.3.0
- Require go.vipengele.org/resilience v0.2.0
