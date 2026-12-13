package httpclient_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"

	"go.vipengele.org/httpclient"
)

func Example() {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"method":%q,"path":%q}`, r.Method, r.URL.Path)
	}))
	defer server.Close()

	client, err := httpclient.New(httpclient.WithBaseURL(server.URL + "/api"))
	if err != nil {
		fmt.Println(err)

		return
	}

	var out struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	}

	err = client.Post("/widgets").
		BodyJSON(map[string]string{"name": "sprocket"}).
		JSON(context.Background(), &out)
	if err != nil {
		fmt.Println(err)

		return
	}

	fmt.Println(out.Method, out.Path)
	// Output: POST /api/widgets
}
