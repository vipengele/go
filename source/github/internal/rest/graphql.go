package rest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
)

const cursorVariable = "cursor"

var graphQLName = regexp.MustCompile(`^[_A-Za-z][_0-9A-Za-z]*$`)

// A GraphQLQuery is one query operation. It cannot hold a mutation that runs: the document sent is
// the keyword query, Name and Text, and the request asks GitHub to run the operation Name.
type GraphQLQuery struct {
	// Name is the name of the operation, a GraphQL name: ASCII letters, digits and underscores, the
	// first of them no digit.
	Name string
	// Text is everything after the name: the variable declarations, if any, and the selection.
	Text string
	// Variables are the values of the declared variables, sent as JSON.
	Variables map[string]any
}

// PageInfo says whether a connection has a further page and where it starts. The pageInfo object of
// an answer decodes into it.
type PageInfo struct {
	HasNextPage bool   `json:"hasNextPage"`
	EndCursor   string `json:"endCursor"`
}

// Query runs query, sent and resent as a read, and decodes the data of the answer into out. When the
// answer reports an error or holds no data it returns a *GraphQLError and leaves out untouched, so
// that partial data is never taken for the whole. It refuses a Name that is not a GraphQL name before
// anything is sent.
func (c *Client) Query(ctx context.Context, query GraphQLQuery, out any) error {
	if !graphQLName.MatchString(query.Name) {
		return fmt.Errorf("github: %q is not a GraphQL name", query.Name)
	}

	resp, err := c.Read(ctx, Request{
		Method: http.MethodPost,
		Path:   graphQLURL(c.apiURL),
		Body: struct {
			Query         string         `json:"query"`
			OperationName string         `json:"operationName"`
			Variables     map[string]any `json:"variables,omitempty"`
		}{"query " + query.Name + " " + query.Text, query.Name, query.Variables},
		graphQL: true,
	})
	if err != nil {
		return err
	}

	data, entries, err := decodeGraphQL(resp.Body)

	switch {
	case err != nil:
		return fmt.Errorf("github: query %s: %w", query.Name, err)
	case len(entries) > 0 || len(data) == 0 || bytes.Equal(data, []byte("null")):
		return &GraphQLError{Operation: query.Name, Errors: entries}
	}

	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("github: query %s: %w", query.Name, err)
	}

	return nil
}

// QueryPages runs query once for each page of a connection and hands the data of each to page, which
// returns the PageInfo of the connection. The variable cursor, which Text declares and Variables does
// not hold, is absent for the first page and the end cursor of the page before for each other one.
//
// An error from page ends the call and is returned as it is. A page that announces another without a
// cursor to it, or with one an earlier page gave, is an error. So is more to read after maxPages
// pages, 40 when zero: a *PageLimitError. A negative maxPages is refused before anything is sent.
func (c *Client) QueryPages(ctx context.Context, query GraphQLQuery, maxPages int, page func(data json.RawMessage) (PageInfo, error)) error {
	opts, err := ListOptions{MaxPages: maxPages}.withDefaults()
	if err != nil {
		return err
	}

	if _, ok := query.Variables[cursorVariable]; ok {
		return fmt.Errorf("github: query %s: the variable %s is set by the paging", query.Name, cursorVariable)
	}

	variables := map[string]any{}
	maps.Copy(variables, query.Variables)
	query.Variables = variables

	seen := map[string]bool{}

	for range opts.MaxPages {
		var data json.RawMessage
		if err := c.Query(ctx, query, &data); err != nil {
			return err
		}

		info, err := page(data)

		switch {
		case err != nil:
			return err
		case !info.HasNextPage:
			return nil
		case info.EndCursor == "":
			return fmt.Errorf("github: query %s: a page announces another without a cursor", query.Name)
		case seen[info.EndCursor]:
			return fmt.Errorf("github: query %s: the cursor %q came twice", query.Name, info.EndCursor)
		}

		seen[info.EndCursor] = true
		variables[cursorVariable] = info.EndCursor
	}

	return &PageLimitError{Path: requestPath(c.apiURL, graphQLURL(c.apiURL)), MaxPages: opts.MaxPages}
}

// graphQLURL returns the URL of the GraphQL API beside the REST API at apiURL. An Enterprise Server
// has the first at /api/graphql and the second at /api/v3.
func graphQLURL(apiURL string) string {
	return strings.TrimSuffix(apiURL, "/v3") + "/graphql"
}

// decodeGraphQL returns the data and the errors of the body of a GraphQL answer. A field of an entry
// that has another type than GraphQL gives it is left empty, so that the entry still counts.
func decodeGraphQL(body []byte) (data json.RawMessage, entries []GraphQLErrorEntry, err error) {
	var answer *struct {
		Data   json.RawMessage
		Errors []json.RawMessage
	}

	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, nil, err
	}

	if answer == nil {
		return nil, nil, errors.New("the answer is null")
	}

	for _, raw := range answer.Errors {
		var fields struct {
			Type    string
			Message string
			Path    []json.RawMessage
		}

		_ = json.Unmarshal(raw, &fields)

		entry := GraphQLErrorEntry{Type: fields.Type, Message: fields.Message}

		for _, raw := range fields.Path {
			var (
				name  string
				index int
			)

			if json.Unmarshal(raw, &name) == nil {
				entry.Path = append(entry.Path, name)
			} else if json.Unmarshal(raw, &index) == nil {
				entry.Path = append(entry.Path, index)
			}
		}

		entries = append(entries, entry)
	}

	return answer.Data, entries, nil
}

// reportsRateLimit reports whether body, that of a GraphQL answer of status 200, names a rate limit
// in its errors. The type of an entry decides when it has one. An entry without a type names one only
// when its message begins, ignoring case, as GitHub's own do: a message can quote the caller's values,
// so the same words further on say nothing.
func reportsRateLimit(body []byte) bool {
	_, entries, _ := decodeGraphQL(body)

	return slices.ContainsFunc(entries, func(e GraphQLErrorEntry) bool {
		if e.Type != "" {
			return e.Type == "RATE_LIMITED" || e.Type == "RATE_LIMIT"
		}

		message := strings.ToLower(e.Message)

		return strings.HasPrefix(message, "api rate limit") ||
			strings.HasPrefix(message, "you have exceeded a secondary rate limit")
	})
}
