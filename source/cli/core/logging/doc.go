// Package logging builds the process-wide logger of a command-line program from a level name and
// an output [spec.Format], as a Redacting logger of the package go.vipengele.org/commons/logging,
// which holds the redaction rules, the field names and the levels every record follows.
//
// Redaction has two layers, both built from one [go.vipengele.org/commons/logging.Redaction] and
// both always present. A [slog.Handler] wrapper redacts the message and attributes of every record
// before the handler formats it, and a [go.vipengele.org/commons/logging.RedactingWriter] beneath
// the handler redacts the lines it writes, along with any other text a caller writes to the same
// destination through it.
//
// Tests assert on records with the package go.vipengele.org/commons/logging/logtest.
package logging
