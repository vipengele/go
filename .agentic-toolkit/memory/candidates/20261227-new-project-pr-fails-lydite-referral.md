---
about: "a pull request adding a project fails lydite/referral as 'exemption change not isolated', because gt repo sync renders .lydite/exemptions.yml from the new gomod entry; a maintainer has to take it"
saw:
  - .lydite/exemptions.yml
  - .gt-repo.yaml
---

PR #826 (source/ai/core): the lydite results comment fails `exemption change not isolated` with
"`.lydite/exemptions.yml` must be the only path a change touches ... split this into two pull requests",
and the author's comment says splitting would leave one half inconsistent. The pull request was merged by
the maintainer. `.lydite/exemptions.yml` lists each project's go.mod and go.sum and says it is managed by gt.
PR #604 (source/host) body announces the same referral. Read with
`gh api repos/vipengele/go/issues/826/comments`.
