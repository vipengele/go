package jsonschema

import (
	"flag"
	"os"
	"testing"
)

// TestMain registers -update, which makes the golden tests rewrite their
// files. The flag is looked up by name, since a package-level flag variable
// would be a global.
func TestMain(m *testing.M) {
	flag.Bool("update", false, "rewrite the golden files in testdata")
	os.Exit(m.Run())
}

func updating() bool {
	f := flag.Lookup("update")
	return f != nil && f.Value.String() == "true"
}
