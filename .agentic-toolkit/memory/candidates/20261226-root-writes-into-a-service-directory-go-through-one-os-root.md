---
about: "root writing into a directory an unprivileged account owns must use one os.Root and the created handle, never state.Replace or a path"
saw:
  - "giving the self-update record and lock to the service's account when root writes them"
---

`Replace` in `source/cli/state/write.go` reopens its temporary file by path (`prepare`, `openForSync`) and
chmods what it finds, because an editor may have replaced that file. When root writes into a directory
another account owns, that account can swap the name for a link and make root chmod any file.
`writeOwned` in the same file therefore writes, chowns, chmods and syncs through the handle it created and
renames inside one `os.Root`. The file takes the owner of the directory, never that of the file it
replaces, or an account that lost the directory would keep a file root acts on; `openOwned` in `source/filelock/filelock.go` does the same for the lock file,
which gets its owner under a temporary name and is hard-linked into place, so it is never seen unowned and
never unlinked. `os.Root` refuses every absolute symbolic link, one that stays in the directory included.
`source/update/state.go` and `source/update/githubcache.go` also write through `state.SaveJSON` and do not
pass `WithInheritedOwner`.
