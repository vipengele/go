package github

// An Actor is the account behind something on GitHub. ID is the account's database id and the
// identity to compare; it is zero when GitHub gives none. Login is the account's name: an ordinary
// App's bot is spelled as the REST API spells it, its name followed by [bot], with the Type Bot, but
// GitHub can spell one account differently between reads. An account GitHub has deleted is an empty
// Actor.
type Actor struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}
