package github

import "context"

// Viewer reads the account the client is authenticated as. GitHub refuses the call without
// credentials, and to the installation token of an App.
func (r reads) Viewer(ctx context.Context) (*Actor, error) {
	return get[Actor](ctx, r.rest, "/user")
}
