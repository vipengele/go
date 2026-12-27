---
about: "Inside a user namespace, chown to an id the namespace does not map fails with EINVAL, which fs.ErrPermission does not match"
saw:
  - source/update/install.go
---

`keepOwner` in `source/update/install.go` ignores only an error matching `fs.ErrPermission` for a user
other than root. A file whose group the user namespace does not map is reported with the overflow gid
(65534), and giving the staged file that gid returns EINVAL, so the install fails. Reproduced on Linux
as uid 1001 under `unshare -U --map-user=1001 --map-group=1001`, on an executable of group 3000.
