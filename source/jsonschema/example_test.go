package jsonschema_test

import (
	"encoding/json"
	"fmt"
	"strings"

	"go.vipengele.org/jsonschema"
)

type Tag struct {
	Name  string  `json:"name"`
	Color *string `json:"color,omitempty"`
}

type Note struct {
	ID   int64          `json:"id"`
	Text string         `json:"text"`
	Tags []Tag          `json:"tags"`
	Meta map[string]any `json:"meta,omitempty"`
}

func ExampleFor() {
	schema, err := jsonschema.For[Note]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(schema))
	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "$ref": "#/$defs/Note",
	//   "$defs": {
	//     "Note": {
	//       "type": "object",
	//       "properties": {
	//         "id": {
	//           "type": "integer",
	//           "minimum": -9223372036854775808,
	//           "maximum": 9223372036854775807
	//         },
	//         "text": {
	//           "type": "string"
	//         },
	//         "tags": {
	//           "type": [
	//             "array",
	//             "null"
	//           ],
	//           "items": {
	//             "$ref": "#/$defs/Tag"
	//           }
	//         },
	//         "meta": {
	//           "type": "object",
	//           "additionalProperties": {}
	//         }
	//       },
	//       "required": [
	//         "id",
	//         "text",
	//         "tags"
	//       ]
	//     },
	//     "Tag": {
	//       "type": "object",
	//       "properties": {
	//         "name": {
	//           "type": "string"
	//         },
	//         "color": {
	//           "type": "string"
	//         }
	//       },
	//       "required": [
	//         "name"
	//       ]
	//     }
	//   }
	// }
}

type Priority string

func (Priority) JSONSchemaEnum() []Priority { return []Priority{"low", "normal", "urgent"} }

var _ jsonschema.Enum[Priority] = Priority("")

type Task struct {
	Title    string   `json:"title"`
	Priority Priority `json:"priority"`
}

func ExampleEnum() {
	schema, err := jsonschema.For[Task]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(schema))
	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "$ref": "#/$defs/Task",
	//   "$defs": {
	//     "Priority": {
	//       "type": "string",
	//       "enum": [
	//         "low",
	//         "normal",
	//         "urgent"
	//       ]
	//     },
	//     "Task": {
	//       "type": "object",
	//       "properties": {
	//         "title": {
	//           "type": "string"
	//         },
	//         "priority": {
	//           "$ref": "#/$defs/Priority"
	//         }
	//       },
	//       "required": [
	//         "title",
	//         "priority"
	//       ]
	//     }
	//   }
	// }
}

// Slug marshals as a lower-case string and describes that form itself.
type Slug string

func (s Slug) MarshalText() ([]byte, error) { return []byte(strings.ToLower(string(s))), nil }

func (Slug) JSONSchema() json.RawMessage {
	return json.RawMessage(`{"type":"string","pattern":"^[a-z0-9-]+$"}`)
}

var _ jsonschema.Schemer = Slug("")

type Page struct {
	Slug Slug `json:"slug"`
}

func ExampleSchemer() {
	schema, err := jsonschema.For[Page]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(schema))
	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "$ref": "#/$defs/Page",
	//   "$defs": {
	//     "Page": {
	//       "type": "object",
	//       "properties": {
	//         "slug": {
	//           "$ref": "#/$defs/Slug"
	//         }
	//       },
	//       "required": [
	//         "slug"
	//       ]
	//     },
	//     "Slug": {
	//       "type": "string",
	//       "pattern": "^[a-z0-9-]+$"
	//     }
	//   }
	// }
}

type Account struct {
	Email string  `json:"email" description:"Login address."`
	Plan  *string `json:"plan" description:"Subscription plan, if any."`
}

func ExampleFor_description() {
	schema, err := jsonschema.For[Account]()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(schema))
	// Output:
	// {
	//   "$schema": "https://json-schema.org/draft/2020-12/schema",
	//   "$ref": "#/$defs/Account",
	//   "$defs": {
	//     "Account": {
	//       "type": "object",
	//       "properties": {
	//         "email": {
	//           "description": "Login address.",
	//           "type": "string"
	//         },
	//         "plan": {
	//           "description": "Subscription plan, if any.",
	//           "type": [
	//             "string",
	//             "null"
	//           ]
	//         }
	//       },
	//       "required": [
	//         "email"
	//       ]
	//     }
	//   }
	// }
}
