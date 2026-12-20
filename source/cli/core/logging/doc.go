// Package logging builds the process-wide logger of a command-line program from a level name and
// an output [spec.Format], as a Redacting logger of the package go.vipengele.org/commons/logging,
// which holds the field names and the levels every record follows, and of the redaction rules of
// go.vipengele.org/commons/redaction.
//
// Redaction has two layers, both built from the one [go.vipengele.org/commons/redaction.Redaction]
// a caller passes in [Options], and both always present. Setup adds no rule of its own, so the zero
// Redaction redacts nothing; the cli package passes HTTP credentials and personal identity data,
// and what its WithRedaction options add. A [slog.Handler] wrapper redacts the message and attributes of every record
// before the handler formats it, and a [go.vipengele.org/commons/redaction.Writer] beneath
// the handler redacts the lines it writes, along with any other text a caller writes to the same
// destination through it.
//
// Tests assert on records with the package go.vipengele.org/commons/logging/logtest.
package logging
