---
about: "a nested go.mod under a project directory is allowed; the no-nesting check is gone"
saw:
  - docs/adr/0060-an-adapter-lives-with-the-project-it-adapts-as-a-nested-module.md
  - .github/actions/changed-projects/detect.sh
  - source/httpserver/telemetry/go.mod
targets: project-directory-holds-no-other-go-mod
verdict: now-false
---

ADR-0060 allows nested projects, and `source/httpserver/telemetry` is one.
`.github/actions/changed-projects/detect.sh` gives a changed file to the longest matching project
directory (`owner`, about line 39) and `grep -n 'nest\|overlap' detect.sh` shows no containment
failure. `.github/actions/verify-sibling-deps/verify.sh`, which the note anchors, does not exist.
The part that stands: every go.mod under source/ must be a real project of the repository.
