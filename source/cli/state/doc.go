// Package state replaces files so that a reader sees either the old content or the new, never a
// partial write, and so that the new content survives a crash once a call returns.
//
// A file is written to a temporary file in the destination's directory, given its final mode,
// synced, renamed over the destination, and the directory is synced so the rename itself is
// durable. Rename is atomic only within one filesystem, which is why the temporary file lives
// beside the destination.
//
// The temporary file is synced through a handle open for reading and writing, which Windows
// requires to flush a file. Windows cannot sync a directory, and NTFS journals the rename itself,
// so on Windows the directory sync is skipped.
//
// The new file belongs to the account that writes it. When root writes the state of an unprivileged
// account, WithInheritedOwner gives the file to that account, the owner of the directory.
//
// The package takes paths and nothing more: it resolves no directories, takes no lock and creates
// no directory, so writing into a directory that does not exist is an error.
//
// On every failure it reports, the package removes its temporary file. A process killed between
// creating the temporary file and renaming it leaves a file named .<base>.tmp-* beside the
// destination, where <base> is the destination's file name. The destination itself holds the old
// content or the new in full. The leftover file is accepted, and nothing sweeps it.
package state
