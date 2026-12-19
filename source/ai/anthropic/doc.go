// Package anthropic is the Anthropic adapter of [go.vipengele.org/ai/conversational]: it implements
// conversational.Model over the Anthropic Messages API.
//
// The httpclient.Client given to the adapter must have no timeout or bulkhead filter that holds its
// deadline until the response body closes, since it would cut a stream mid-response.
package anthropic
