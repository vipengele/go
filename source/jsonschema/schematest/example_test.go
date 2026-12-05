package schematest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"go.vipengele.org/jsonschema"
	"go.vipengele.org/jsonschema/schematest"
)

type Report struct {
	Title string `json:"title"`
	Pages int    `json:"pages"`
}

// recorder keeps the message Assert reports. Fatalf ends the calling goroutine as the real one
// does, so the example calls Assert on a goroutine of its own.
type recorder struct {
	testing.TB

	message string
}

func (r *recorder) Helper() {}

func (r *recorder) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func ExampleAssert() {
	dir, err := os.MkdirTemp("", "schematest-example-")
	if err != nil {
		fmt.Println(err)

		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	// An ambient JSONSCHEMA_UPDATE=1 would rewrite the stale file instead of reporting it.
	const updateEnv = "JSONSCHEMA_UPDATE"
	if previous, ok := os.LookupEnv(updateEnv); ok {
		defer func() { _ = os.Setenv(updateEnv, previous) }()
	} else {
		defer func() { _ = os.Unsetenv(updateEnv) }()
	}
	if err := os.Setenv(updateEnv, ""); err != nil {
		fmt.Println(err)

		return
	}

	// The committed file goes stale when the type changes without it.
	golden, err := jsonschema.For[Report]()
	if err != nil {
		fmt.Println(err)

		return
	}
	stale := strings.Replace(string(golden), `"pages"`, `"page_count"`, 1)
	path := filepath.Join(dir, "report.schema.json")
	if err := os.WriteFile(path, []byte(stale), 0o600); err != nil {
		fmt.Println(err)

		return
	}

	r := &recorder{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		schematest.Assert[Report](r, path)
	}()
	<-done

	fmt.Print(strings.ReplaceAll(r.message, dir, "testdata"))
	// Output:
	// schematest: testdata/report.schema.json is stale against the schema of schematest_test.Report:
	// @@ -8,7 +8,7 @@
	//          "title": {
	//            "type": "string"
	//          },
	// -        "page_count": {
	// +        "pages": {
	//            "type": "integer"
	//          }
	//        },
	// run the test with JSONSCHEMA_UPDATE=1 to rewrite it
}
