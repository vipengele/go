---
about: "launchd-exit-codes-are-unverified-on-hardware says CI has no macOS runner"
saw:
  - ".github/workflows/ci-test.yml has the job test-keychain on macos-latest"
---
The note's claim that CI has no macOS runner does not hold: `.github/workflows/ci-test.yml` runs
`test-keychain` on `macos-latest` for `source/keychain`. That job runs only the keychain suite, so
the launchd fixtures of `source/daemon/service` are still unchecked on hardware.
