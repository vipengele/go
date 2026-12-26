//go:build !unix

package update

// ownerOf is never called: only the effective uid 0 asks for an owner, and no process has it here.
func ownerOf(string) (int, error) {
	return 0, nil
}
