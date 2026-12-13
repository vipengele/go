---
name: filelistener-accepts-unixgram-descriptors
kind: gotcha
description: net.FileListener wraps a unixgram descriptor as a UnixListener without error, so systemd Listeners rejects it by Addr().Network().
anchors:
  - path: source/daemon/systemd/listeners.go
    blob: 2c4a905830f4
confidence: verified
---

A `LISTEN_FDS` descriptor from `ListenDatagram=` on a unix socket is not refused by `net.FileListener`: it
returns a `*net.UnixListener` whose `Addr().Network()` is `"unixgram"`. `source/daemon/systemd/listeners.go:148`
checks the network and closes it with "not a stream socket" (`:150`). A UDP descriptor, by contrast, makes
`net.FileListener` itself fail. Either way the caller closes every listener opened so far and every
remaining inherited descriptor.
