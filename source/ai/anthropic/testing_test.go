package anthropic

import (
	"testing"

	"go.vipengele.org/httpclient"
	"go.vipengele.org/httpclient/httpclienttest"
)

const testKey = "sk-secret"

const messageJSON = `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`

func scriptedClient(t *testing.T, opts []httpclient.Option, steps ...httpclienttest.Step) (*httpclient.Client, *httpclienttest.Transport) {
	t.Helper()
	tr := httpclienttest.New(t, steps...)
	c, err := httpclient.New(append(opts, httpclient.WithEngine(tr))...)
	if err != nil {
		t.Fatal(err)
	}
	return c, tr
}
