package schematest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"go.vipengele.org/jsonschema"
)

// recorder records what Assert and AssertType report. It embeds testing.TB to satisfy the
// interface's unexported method; any method it does not override panics on the nil embedded value.
// Fatalf ends the calling goroutine with runtime.Goexit, as the real one does, unless returns is
// set, so run calls the helper on a goroutine of its own.
type recorder struct {
	testing.TB

	returns bool
	helpers int
	fatals  []string
	logs    []string
}

func (r *recorder) Helper() { r.helpers++ }

func (r *recorder) Fatalf(format string, args ...any) {
	r.fatals = append(r.fatals, fmt.Sprintf(format, args...))
	if !r.returns {
		runtime.Goexit()
	}
}

func (r *recorder) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *recorder) message() string { return strings.Join(r.fatals, "\n") }

// run calls assert with r on its own goroutine and waits for it to return or to stop at Fatalf.
func run(r *recorder, assert func(testing.TB)) *recorder {
	done := make(chan struct{})
	go func() {
		defer close(done)
		assert(r)
	}()
	<-done
	return r
}

// assertWidget runs Assert for widget against path with a recorder whose Fatalf exits.
func assertWidget(path string) *recorder {
	return run(&recorder{}, func(t testing.TB) { Assert[widget](t, path) })
}

type widget struct {
	Name  string   `json:"name"`
	Count int      `json:"count,omitempty"`
	Tags  []string `json:"tags"`
}

type widgetV2 struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// subscription carries a channel, which has no JSON form, so its schema fails to generate.
type subscription struct {
	Updates chan int `json:"updates"`
}

func widgetSchema(t *testing.T) []byte {
	t.Helper()
	b, err := jsonschema.For[widget]()
	if err != nil {
		t.Fatalf("generate widget: %v", err)
	}
	return b
}

func writeFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

func staleSchema(t *testing.T) []byte {
	t.Helper()
	b, err := jsonschema.For[widgetV2]()
	if err != nil {
		t.Fatalf("generate widgetV2: %v", err)
	}
	return b
}

func TestAssertPassesOnFreshFile(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	writeFile(t, path, widgetSchema(t))

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed on a fresh file:\n%s", r.message())
	}
	if r.helpers == 0 {
		t.Error("Assert did not call Helper")
	}
	if len(r.logs) != 0 {
		t.Errorf("Assert logged outside update mode: %q", r.logs)
	}
}

func TestAssertFailsOnStaleFileWithDiff(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	stale := staleSchema(t)
	writeFile(t, path, stale)

	r := assertWidget(path)

	msg := r.message()
	if len(r.fatals) != 1 {
		t.Fatalf("fatals = %d, want 1; message:\n%s", len(r.fatals), msg)
	}
	for _, want := range []string{"@@ ", `-        "label": {`, `+        "count": {`, updateEnv + "=1", path} {
		if !strings.Contains(msg, want) {
			t.Errorf("message does not contain %q:\n%s", want, msg)
		}
	}
	if strings.Contains(msg, "line endings") {
		t.Errorf("message blames line endings for a content difference:\n%s", msg)
	}
	if got := readFile(t, path); !bytes.Equal(got, stale) {
		t.Error("Assert rewrote a stale file outside update mode")
	}
}

func TestAssertFailsOnMissingFile(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")

	r := assertWidget(path)

	msg := r.message()
	if len(r.fatals) != 1 {
		t.Fatalf("fatals = %d, want 1; message:\n%s", len(r.fatals), msg)
	}
	if !strings.Contains(msg, path) || !strings.Contains(msg, updateEnv+"=1") {
		t.Errorf("message does not name the path and the update switch:\n%s", msg)
	}
	if _, err := os.Stat(path); err == nil {
		t.Error("Assert created the file outside update mode")
	}
}

func TestAssertPassesOnCRLFFile(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	writeFile(t, path, bytes.ReplaceAll(widgetSchema(t), []byte("\n"), []byte("\r\n")))

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed on a CRLF copy of the schema:\n%s", r.message())
	}
}

func TestAssertReportsLoneCarriageReturnAsLineEndings(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	schema := widgetSchema(t)
	writeFile(t, path, bytes.Replace(schema, []byte("\n"), []byte("\r\r\n"), 1))

	r := assertWidget(path)

	msg := r.message()
	if len(r.fatals) != 1 {
		t.Fatalf("fatals = %d, want 1; message:\n%s", len(r.fatals), msg)
	}
	if !strings.Contains(msg, "line endings only") {
		t.Errorf("message does not say the difference is in line endings only:\n%s", msg)
	}
}

func TestAssertUpdateWritesMissingFile(t *testing.T) {
	t.Setenv(updateEnv, "1")
	path := filepath.Join(t.TempDir(), "widget.schema.json")

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed in update mode:\n%s", r.message())
	}
	if len(r.logs) != 1 || !strings.Contains(r.logs[0], path) {
		t.Errorf("logs = %q, want one naming %s", r.logs, path)
	}
	if got := readFile(t, path); !bytes.Equal(got, widgetSchema(t)) {
		t.Errorf("written file = %q, want the generated schema", got)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&^0o644 != 0 {
		t.Errorf("file mode = %v, want at most %v", info.Mode().Perm(), os.FileMode(0o644))
	}

	t.Setenv(updateEnv, "")
	if r := assertWidget(path); len(r.fatals) != 0 {
		t.Errorf("written file does not pass:\n%s", r.message())
	}
}

func TestAssertUpdateRewritesStaleFile(t *testing.T) {
	t.Setenv(updateEnv, "1")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	writeFile(t, path, staleSchema(t))

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed in update mode:\n%s", r.message())
	}
	if len(r.logs) != 1 {
		t.Errorf("logs = %q, want one write", r.logs)
	}
	if got := readFile(t, path); !bytes.Equal(got, widgetSchema(t)) {
		t.Errorf("rewritten file = %q, want the generated schema", got)
	}
}

func TestAssertUpdateLeavesCRLFFileUntouched(t *testing.T) {
	t.Setenv(updateEnv, "1")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	crlf := bytes.ReplaceAll(widgetSchema(t), []byte("\n"), []byte("\r\n"))
	writeFile(t, path, crlf)

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed in update mode:\n%s", r.message())
	}
	if len(r.logs) != 0 {
		t.Errorf("logs = %q, want no write", r.logs)
	}
	if got := readFile(t, path); !bytes.Equal(got, crlf) {
		t.Errorf("CRLF file changed to %q", got)
	}
}

func TestAssertUpdateCreatesMissingDirectory(t *testing.T) {
	t.Setenv(updateEnv, "1")
	dir := filepath.Join(t.TempDir(), "nested", "schemas")
	path := filepath.Join(dir, "widget.schema.json")

	r := assertWidget(path)

	if len(r.fatals) != 0 {
		t.Fatalf("Assert failed in update mode:\n%s", r.message())
	}
	if got := readFile(t, path); !bytes.Equal(got, widgetSchema(t)) {
		t.Errorf("written file = %q, want the generated schema", got)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("stat %s: %v", dir, err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&^0o755 != 0 {
		t.Errorf("directory mode = %v, want at most %v", info.Mode().Perm(), os.FileMode(0o755))
	}
}

func TestAssertUpdateFailsWhenPathIsADirectory(t *testing.T) {
	t.Setenv(updateEnv, "1")
	path := t.TempDir()

	r := assertWidget(path)

	msg := r.message()
	if len(r.fatals) != 1 || !strings.Contains(msg, path) {
		t.Fatalf("fatals = %q, want one naming %s", r.fatals, path)
	}
	if len(r.logs) != 0 {
		t.Errorf("logs = %q, want no write", r.logs)
	}
}

func TestAssertUpdateOnlyOnExactlyOne(t *testing.T) {
	for _, value := range []string{"true", "yes", "0", " 1", "01"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv(updateEnv, value)
			path := filepath.Join(t.TempDir(), "widget.schema.json")
			stale := staleSchema(t)
			writeFile(t, path, stale)

			r := assertWidget(path)

			if len(r.fatals) != 1 {
				t.Errorf("fatals = %d, want 1; message:\n%s", len(r.fatals), r.message())
			}
			if len(r.logs) != 0 {
				t.Errorf("logs = %q, want no write", r.logs)
			}
			if got := readFile(t, path); !bytes.Equal(got, stale) {
				t.Errorf("%s=%q rewrote the file", updateEnv, value)
			}
		})
	}
}

func TestAssertFailsOnGenerationError(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "subscription.schema.json")

	r := run(&recorder{}, func(t testing.TB) { Assert[subscription](t, path) })

	msg := r.message()
	if len(r.fatals) != 1 {
		t.Fatalf("fatals = %d, want 1; message:\n%s", len(r.fatals), msg)
	}
	for _, want := range []string{"subscription.Updates", "chan int"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message does not contain %q:\n%s", want, msg)
		}
	}
}

func TestAssertTypeFailsOnNilType(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "nil.schema.json")

	r := run(&recorder{}, func(t testing.TB) { AssertType(t, nil, path) })

	msg := r.message()
	if len(r.fatals) != 1 || !strings.Contains(msg, "nil type") {
		t.Fatalf("fatals = %q, want one saying the type is nil", r.fatals)
	}
	if r.helpers == 0 {
		t.Error("AssertType did not call Helper")
	}
}

func TestAssertTypePassesOnFreshFile(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	writeFile(t, path, widgetSchema(t))

	r := run(&recorder{}, func(t testing.TB) { AssertType(t, reflect.TypeFor[*widget](), path) })

	if len(r.fatals) != 0 {
		t.Fatalf("AssertType failed on a fresh file:\n%s", r.message())
	}
}

// TestFailureEndsTheCheck runs each failure with a recorder whose Fatalf returns, so a check that
// carried on after reporting would report again, log or write.
func TestFailureEndsTheCheck(t *testing.T) {
	tests := []struct {
		name   string
		update string
		assert func(t testing.TB, path string)
		// setup prepares the path in dir and returns it.
		setup func(t *testing.T, dir string) string
	}{
		{
			name:   "nil type",
			update: "1",
			assert: func(t testing.TB, path string) { AssertType(t, nil, path) },
			setup:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "missing.schema.json") },
		},
		{
			name:   "generation error",
			update: "1",
			assert: func(t testing.TB, path string) { Assert[subscription](t, path) },
			setup:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "missing.schema.json") },
		},
		{
			name:   "missing file",
			update: "",
			assert: func(t testing.TB, path string) { Assert[widget](t, path) },
			setup:  func(_ *testing.T, dir string) string { return filepath.Join(dir, "missing.schema.json") },
		},
		{
			name:   "path is a directory",
			update: "1",
			assert: func(t testing.TB, path string) { Assert[widget](t, path) },
			setup:  func(_ *testing.T, dir string) string { return dir },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(updateEnv, tt.update)
			dir := t.TempDir()
			path := tt.setup(t, dir)

			r := run(&recorder{returns: true}, func(tb testing.TB) { tt.assert(tb, path) })

			if len(r.fatals) != 1 {
				t.Errorf("fatals = %d, want 1; message:\n%s", len(r.fatals), r.message())
			}
			if len(r.logs) != 0 {
				t.Errorf("logs = %q, want none after a failure", r.logs)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatalf("read %s: %v", dir, err)
			}
			if len(entries) != 0 {
				t.Errorf("%s holds %d entries after a failure, want none", dir, len(entries))
			}
		})
	}
}

// Each function on the call path marks itself a helper, so a failure is reported at the caller's
// line: Assert and check, AssertType and check, and write on a rewrite.
func TestHelpersMarkEveryFrameOfTheCallPath(t *testing.T) {
	t.Setenv(updateEnv, "")
	dir := t.TempDir()
	fresh := filepath.Join(dir, "widget.schema.json")
	writeFile(t, fresh, widgetSchema(t))

	assertHelpers := run(&recorder{}, func(tb testing.TB) { Assert[widget](tb, fresh) }).helpers
	typeHelpers := run(&recorder{}, func(tb testing.TB) { AssertType(tb, reflect.TypeFor[widget](), fresh) }).helpers
	if assertHelpers != 2 {
		t.Errorf("Assert marked %d helpers, want 2", assertHelpers)
	}
	if typeHelpers != 2 {
		t.Errorf("AssertType marked %d helpers, want 2", typeHelpers)
	}

	t.Setenv(updateEnv, "1")
	stale := filepath.Join(dir, "stale.schema.json")
	writeFile(t, stale, staleSchema(t))
	if got := assertWidget(stale).helpers; got != 3 {
		t.Errorf("a rewrite marked %d helpers, want 3", got)
	}
}

func TestAssertTypeFailsOnStaleFile(t *testing.T) {
	t.Setenv(updateEnv, "")
	path := filepath.Join(t.TempDir(), "widget.schema.json")
	writeFile(t, path, staleSchema(t))

	r := run(&recorder{}, func(tb testing.TB) { AssertType(tb, reflect.TypeFor[widget](), path) })

	if msg := r.message(); len(r.fatals) != 1 || !strings.Contains(msg, "is stale") {
		t.Fatalf("fatals = %q, want one saying the file is stale", r.fatals)
	}
}

// writeFailure runs Assert in update mode against a path under a directory that cannot be written
// to and returns what it reported. It skips where permissions do not stop the write.
func writeFailure(t *testing.T, rel string) *recorder {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop this process from writing")
	}
	t.Setenv(updateEnv, "1")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatalf("chmod %s: %v", dir, err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	return assertWidget(filepath.Join(dir, rel))
}

func TestAssertUpdateFailsWhenTheDirectoryCannotBeCreated(t *testing.T) {
	r := writeFailure(t, filepath.Join("sub", "widget.schema.json"))

	if msg := r.message(); len(r.fatals) != 1 || !strings.Contains(msg, "write ") {
		t.Fatalf("fatals = %q, want one reporting the write", r.fatals)
	}
	if len(r.logs) != 0 {
		t.Errorf("logs = %q, want no write", r.logs)
	}
}

func TestAssertUpdateFailsWhenTheFileCannotBeWritten(t *testing.T) {
	r := writeFailure(t, "widget.schema.json")

	if msg := r.message(); len(r.fatals) != 1 || !strings.Contains(msg, "write ") {
		t.Fatalf("fatals = %q, want one reporting the write", r.fatals)
	}
	if len(r.logs) != 0 {
		t.Errorf("logs = %q, want no write", r.logs)
	}
}
