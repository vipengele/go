package envelope_test

import (
	"fmt"
	"os"

	"go.vipengele.org/commons/envelope"
)

func ExampleWrite() {
	type status struct {
		Version string `json:"version"`
		Healthy bool   `json:"healthy"`
	}
	if err := envelope.Write(os.Stdout, 1, status{Version: "v1.0.0", Healthy: true}); err != nil {
		fmt.Println(err)
	}
	// Output:
	// {
	//   "schema": 1,
	//   "version": "v1.0.0",
	//   "healthy": true
	// }
}
