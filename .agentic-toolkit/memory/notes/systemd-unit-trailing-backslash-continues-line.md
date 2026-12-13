---
name: systemd-unit-trailing-backslash-continues-line
kind: gotcha
description: renderUnit never lets a raw WorkingDirectory= or Description= line end in a backslash, because systemd continues the line and could swallow the next directive such as User=.
anchors:
  - path: source/daemon/service/systemd_unit.go
    blob: 318b6d2baa9c
confidence: verified
---

`WorkingDirectory=` and `Description=` are written raw with only `%` doubled (`source/daemon/service/systemd_unit.go:44-53`). A line ending in an odd run of backslashes is joined with the next one, which for a system unit can swallow `User=` and run the service as root. So Description drops trailing backslashes (`:76`, no line when only backslashes) and WorkingDirectory gets a `/` appended (`:100`). Quoted words such as `ExecStart=` are safe because `quoteWord` doubles every backslash. `checkNoContinuation` in `systemd_unit_test.go` fails any golden line ending in an odd backslash run.
