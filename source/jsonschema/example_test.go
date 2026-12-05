package jsonschema_test

import (
	"fmt"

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
