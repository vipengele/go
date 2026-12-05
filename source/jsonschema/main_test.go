package jsonschema

import "os"

// updating reports whether JSONSCHEMA_UPDATE=1 is set, which makes the golden tests rewrite their
// files. The same variable switches the schematest package, so one setting covers the module.
func updating() bool {
	return os.Getenv("JSONSCHEMA_UPDATE") == "1"
}
