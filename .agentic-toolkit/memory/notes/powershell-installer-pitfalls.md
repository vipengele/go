---
name: powershell-installer-pitfalls
kind: gotcha
description: The PowerShell installer runs under irm | iex, so it is one block that throws instead of exit; 5.1's Expand-Archive needs a .zip name, tar.exe is called by System32 path, and the user PATH keeps its registry kind.
anchors:
  - path: source/update/installscript/install.ps1.in
    blob: 7251d0cce791
  - path: source/update/installscript/extract-zip.ps1.in
    blob: 84611484bd06
  - path: source/update/installscript/extract-tar.ps1.in
    blob: ab4db1a640d4
confidence: suspect
---

Read from the templates; the Windows behaviours below were not run here.

- `install.ps1.in:20-25`: under `irm | iex` an `exit` would close the caller's session, so the script is one block that throws; there is no `param()` block because iex runs text, not a script file.
- `install.ps1.in:65`: native commands run through `InvokeTool` with a local `$ErrorActionPreference = 'Continue'`; the explorer reports that Windows PowerShell 5.1 turns redirected stderr into a terminating error under Stop.
- `extract-zip.ps1.in:1-2`: the download is renamed `asset.zip` because 5.1's Expand-Archive refuses any other extension.
- `extract-tar.ps1.in:3`: tar.exe is called from `[Environment]::SystemDirectory`; the explorer reports Git for Windows' GNU tar on PATH reads `C:` as a remote host.
- `install.ps1.in:190-202`: PATH is read with `DoNotExpandEnvironmentNames` and written back with `New-ItemProperty -PropertyType $kind`, because `SetEnvironmentVariable(...,'User')` would write REG_SZ.
