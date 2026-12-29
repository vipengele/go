package github

// An Actor is the account behind something on GitHub, spelled as the REST API spells it: a bot's
// Login is its name followed by [bot], and its Type is Bot. An account GitHub has deleted is an empty
// Actor.
type Actor struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}
