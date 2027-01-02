---
about: "go mod tidy -diff still runs only in the release workflows"
saw:
  - .github/workflows/*.yml
targets: tidy-drops-sibling-require-until-first-import
verdict: still-true
---

`grep -n 'go mod tidy' .github/workflows/*.yml` hits only `toleo-build.yml:145` and
`toleo-validate.yml:50-51`; `ci-build.yml` has none.
