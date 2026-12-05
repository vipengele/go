package schematest

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"go.vipengele.org/jsonschema"
)

// updateEnv is the environment variable that, set to exactly "1", makes Assert and AssertType
// write the committed file from the generated schema instead of failing on a difference.
const updateEnv = "JSONSCHEMA_UPDATE"

// Assert fails t unless the file at path holds the schema [jsonschema.For] generates for T. With
// JSONSCHEMA_UPDATE set to 1 it writes the file instead, when its content differs.
func Assert[T any](t testing.TB, path string) {
	t.Helper()
	check(t, reflect.TypeFor[T](), path)
}

// AssertType fails t unless the file at path holds the schema [jsonschema.Generate] generates for
// typ. With JSONSCHEMA_UPDATE set to 1 it writes the file instead, when its content differs.
func AssertType(t testing.TB, typ reflect.Type, path string) {
	t.Helper()
	if typ == nil {
		t.Fatalf("schematest: AssertType called with a nil type for %s", path)
		return
	}
	check(t, typ, path)
}

// check generates the schema of typ and compares it with the file at path, or writes the file in
// update mode. Each failure is reported once and ends the check, also for a testing.TB whose
// Fatalf returns.
func check(t testing.TB, typ reflect.Type, path string) {
	t.Helper()

	generated, err := jsonschema.Generate(typ)
	if err != nil {
		t.Fatalf("schematest: generate the schema of %s: %v", typ, err)
		return
	}

	update := os.Getenv(updateEnv) == "1"
	committed, err := os.ReadFile(filepath.Clean(path))
	missing := errors.Is(err, fs.ErrNotExist)
	switch {
	case missing && update:
		write(t, path, generated)
		return
	case missing:
		t.Fatalf("schematest: %s does not exist; run the test with %s=1 to write the schema of %s",
			path, updateEnv, typ)
		return
	case err != nil:
		t.Fatalf("schematest: read %s: %v", path, err)
		return
	}

	// The generator never emits a carriage return, so a CRLF in the committed file comes from a
	// checkout that converts line endings and is not a difference in the schema.
	normalised := bytes.ReplaceAll(committed, []byte("\r\n"), []byte("\n"))
	if bytes.Equal(normalised, generated) {
		return
	}
	if update {
		write(t, path, generated)
		return
	}

	msg := "schematest: " + path + " is stale against the schema of " + typ.String()
	if bytes.Equal(bytes.ReplaceAll(committed, []byte("\r"), nil), generated) {
		msg += "; the difference is in line endings only, carriage returns the generator never writes"
	}
	msg += ":\n" + diff(normalised, generated) +
		"run the test with " + updateEnv + "=1 to rewrite it"
	t.Fatalf("%s", msg)
}

// write replaces the file at path with generated, creating its directory, and logs the write.
func write(t testing.TB, path string, generated []byte) {
	t.Helper()
	path = filepath.Clean(path)
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatalf("schematest: write %s: %v", path, err)
		return
	}
	if err := os.WriteFile(path, generated, 0o600); err != nil {
		t.Fatalf("schematest: write %s: %v", path, err)
		return
	}
	t.Logf("schematest: wrote %s (%s=1)", path, updateEnv)
}
