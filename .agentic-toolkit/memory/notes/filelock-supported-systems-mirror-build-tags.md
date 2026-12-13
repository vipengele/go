---
name: filelock-supported-systems-mirror-build-tags
kind: invariant
description: filelock's lock_unix.go build tag and lock_other.go's negation must stay exact mirrors; solaris and illumos are deliberately left to the ErrUnsupported fallback.
anchors:
  - path: source/filelock/lock_unix.go
    blob: 6f0820a833f7
  - path: source/filelock/lock_other.go
    blob: 7a5a3c927410
confidence: verified
---

`source/filelock/lock_unix.go:4` is tagged `linux || darwin || freebsd || netbsd || openbsd || dragonfly`; `lock_other.go:1` is `!(linux || darwin || freebsd || netbsd || openbsd || dragonfly || windows)`. A system in neither file fails to build (`undefined: tryLock`); one in both defines `tryLock` twice. `x/sys` offers `unix.Flock` on solaris and illumos too, but they get `ErrUnsupported` on purpose; supporting them means editing both tags together and vetting `GOOS=solaris` and `GOOS=illumos`.
