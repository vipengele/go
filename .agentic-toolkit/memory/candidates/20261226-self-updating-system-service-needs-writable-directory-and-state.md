---
about: "a self-updating systemd system service needs its binary's whole directory writable and a state directory that needs no HOME; a missing ReadWritePaths entry keeps the unit from starting"
saw:
  - source/daemon/service/systemd.go
  - source/daemon/service/hardening.go
  - source/update/target.go
  - source/daemon/selfupdate/example_test.go
---

The default hardening (`DefaultHardening` in source/daemon/service/hardening.go) mounts /usr and /home read-only, and
the kernel answers a write there with EROFS, which does not match `fs.ErrPermission`: `fsError` in
source/update/target.go tests for it on its own. An exception for the binary's file alone does not help, since an
update creates a file beside it and renames.

systemd refuses to start a unit whose ReadWritePaths= names a directory that does not exist, unless the entry begins
with `-`. `unitHardening` in source/daemon/service/systemd.go writes the directory it adds that way, since the
binary may be a link that later leads elsewhere.

systemd sets no HOME for a system service without User=, so an empty `update.Config.StateDir` fails to resolve and no
update starts. source/daemon/selfupdate/example_test.go sets the `<PREFIX>_HOME` variable.
