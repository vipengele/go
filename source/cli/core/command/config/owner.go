package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// account is who runs "config edit": its effective uid, and how it finds the uid that owns a file.
type account struct {
	euid    int
	ownerOf func(info fs.FileInfo) int
}

// currentAccount returns the account of this process.
func currentAccount() account {
	return account{euid: os.Geteuid(), ownerOf: ownerOf}
}

// checkPath refuses, for the effective uid 0, a path that passes through a directory of an account
// other than root, with an error that names the directory and the uid. That account can change what
// is there at any moment, and so choose what root reads and writes. Any other euid passes.
//
// It follows path as the system does, so a directory a symbolic link leads into is judged with those
// above it. It stops at what does not exist: the last directory judged is where root would create
// the rest. [resolve] has followed path before, so its links do not loop.
func (a account) checkPath(path string) error {
	if a.euid != 0 {
		return nil
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	at, rest := "/", strings.Split(path, "/")
	for {
		info, err := os.Lstat(at)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if link, err := os.Readlink(at); err == nil {
			rest = append(strings.Split(link, "/"), rest...)
			at = filepath.Dir(at)
			if filepath.IsAbs(link) {
				at = "/"
			}
		} else if uid := a.ownerOf(info); info.IsDir() && uid != 0 {
			return fmt.Errorf("%s belongs to uid %d and not to root: run the command as that account", at, uid)
		}
		if len(rest) == 0 {
			return nil
		}
		at, rest = filepath.Join(at, rest[0]), rest[1:]
	}
}
