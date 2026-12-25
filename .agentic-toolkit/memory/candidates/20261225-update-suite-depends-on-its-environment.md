---
about: "the update suite fails in a Docker container (ExampleConfig_Start) and where rm on PATH is a wrapper script (install-script tests exit 127), with nothing wrong in the code"
saw:
  - source/update/example_test.go
  - source/update/installscript/harness_test.go
---

`ExampleConfig_Start` (`source/update/example_test.go`) expects the "Run 'atk update'" notice; inside
a Docker container the update notice says to pull a newer image instead, so its output differs.
The install-script harness (`source/update/installscript/harness_test.go`) links each tool found by
`exec.LookPath` into a directory that is the script's whole `PATH`. Where the first `rm` is a wrapper
that runs the next `rm` on `PATH`, the script ends with `rm: command not found` and status 127.
