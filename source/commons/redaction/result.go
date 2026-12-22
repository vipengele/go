package redaction

// Result is what a [Redactor] returns for a decoded value: the redacted copy and whether anything
// in it was replaced.
type Result[T any] struct {
	// Value is the redacted copy; the input is never changed.
	Value T
	// Redacted reports whether any part of Value differs from the input.
	Redacted bool
}
