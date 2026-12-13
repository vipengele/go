---
name: install-script-signal-traps-must-exit
kind: gotcha
description: install.sh traps INT and TERM separately with an explicit exit; one shared 'trap cleanup EXIT INT TERM' lets the script carry on after the signal.
anchors:
  - path: source/update/installscript/install.sh.in
    blob: 75fbc95bf5fc
confidence: verified
---

`source/update/installscript/install.sh.in:49-51` is `trap cleanup EXIT`, `trap 'cleanup; exit 130' INT`, `trap 'cleanup; exit 143' TERM`. A single `trap cleanup EXIT INT TERM` runs cleanup on the signal and then resumes after the interrupted command, so an interrupted install would continue with its temp directory already removed. The explicit `exit` re-enters cleanup through EXIT, which then finds nothing to remove. Do not "simplify" it to one trap.
