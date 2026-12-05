// Package schematest fails a test when a committed JSON Schema is stale against the Go type it
// describes. [Assert] and [AssertType] generate the schema with [go.vipengele.org/jsonschema.For]
// and [go.vipengele.org/jsonschema.Generate], read the committed file and compare the two byte for
// byte, so the consumer's own go test catches a type that changed without its schema:
//
//	func TestReportSchema(t *testing.T) {
//		schematest.Assert[Report](t, filepath.Join("testdata", "report.schema.json"))
//	}
//
// A stale file fails the test with a unified diff from the committed file to the generated schema.
// A missing file fails it as well, and so does a type the generator does not understand, with the
// type, its field path and the reason.
//
// # Updating
//
// Running the tests with the environment variable JSONSCHEMA_UPDATE set to 1 writes each file
// from the generated schema instead of failing, creating its directory if needed, and logs every
// file it writes. A file whose content already matches is left untouched:
//
//	JSONSCHEMA_UPDATE=1 go test ./...
//
// The switch is an environment variable rather than a test flag so that it never collides with a
// flag the importing test binary registers itself. Any value other than 1 compares.
//
// # Line endings
//
// The generator never writes a carriage return, so a CRLF in the committed file is read as LF: a
// checkout that converts line endings, as Git does on Windows with core.autocrlf, still passes. A
// carriage return anywhere else fails, and the message says the difference is in line endings only.
// Keep the files LF in the repository with a .gitattributes entry such as
//
//	*.schema.json text eol=lf
package schematest
