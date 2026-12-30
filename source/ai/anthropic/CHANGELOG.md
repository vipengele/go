# Changelog

## v0.2.0 - 2026-12-30

### Breaking changes

- **ai:** take the shared types from ai/core (#837) (eee70d5)

### Fixes

- **ai/anthropic:** drop a tool call cut off before its first input (#861) (1e8c679)

### Other changes

- Require go.vipengele.org/ai/conversational/core v0.3.0
- Require go.vipengele.org/commons v0.8.0
- Require go.vipengele.org/httpclient v0.5.0
- Require go.vipengele.org/jsonschema v0.2.2
- Require go.vipengele.org/resilience v0.3.4

## v0.1.1 - 2026-12-26

### Other changes

- align the documentation with the code and the decisions in force (#811) (7713aec)
- Require go.vipengele.org/ai/conversational/core v0.2.0
- Require go.vipengele.org/commons v0.7.0
- Require go.vipengele.org/httpclient v0.4.0
- Require go.vipengele.org/resilience v0.3.3

## v0.1.0 - 2026-12-22

### Features

- **ai/conversational/core:** add a versioned json encoding, model descriptions and digests (#564) (773d4eb)
- **ai/anthropic:** add the Anthropic model with tool use and prompt caching (#493) (245ab4c)

### Other changes

- **release:** release 18 modules (#577) (f74e53c)
- **ai/anthropic:** require conversational/core (#554) (1e43151)
- Require go.vipengele.org/ai/conversational/core v0.1.0
- Require go.vipengele.org/commons v0.6.0
- Require go.vipengele.org/httpclient v0.3.0
- Require go.vipengele.org/resilience v0.3.2
