package keychain

import "context"

// MaxLineLen exposes maxLineLen to the external tests.
const MaxLineLen = maxLineLen

// ExitNotFound exposes exitNotFound to the external tests.
const ExitNotFound = exitNotFound

// ExitDuplicate exposes exitDuplicate to the external tests.
const ExitDuplicate = exitDuplicate

// WithRun replaces the running of security. A status other than 0 is the exit status it fails with.
func WithRun(run func(stdin string, args []string) (stdout string, status int)) Option {
	return func(s *Store) error {
		s.run = func(_ context.Context, stdin string, args ...string) (string, error) {
			stdout, status := run(stdin, args)
			if status != 0 {
				return "", exitError(status)
			}

			return stdout, nil
		}

		return nil
	}
}
