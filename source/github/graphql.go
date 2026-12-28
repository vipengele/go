package github

import (
	"context"
	"encoding/json"

	"go.vipengele.org/github/internal/rest"
)

// A GraphQLQuery is one query operation: its Name, the Text after the name (the variable
// declarations, if any, and the selection) and the values of its Variables. It cannot hold a mutation
// that runs: the document sent is the keyword query, Name and Text, and the request asks GitHub to
// run the operation Name.
type GraphQLQuery = rest.GraphQLQuery

// PageInfo says whether a connection has a further page and where it starts. The pageInfo object of
// an answer decodes into it.
type PageInfo = rest.PageInfo

// Query runs query and decodes the data of the answer into out. When the answer reports an error or
// holds no data it returns a *GraphQLError and leaves out untouched, so that partial data is never
// taken for the whole. It refuses a Name that is not a GraphQL name before anything is sent.
func (r reads) Query(ctx context.Context, query GraphQLQuery, out any) error {
	return r.rest.Query(ctx, query, out)
}

// QueryPages runs query once for each page of a connection and hands the data of each to page, which
// returns the PageInfo of the connection. The variable cursor, which Text declares and Variables does
// not hold, is absent for the first page and the end cursor of the page before for each other one.
//
// An error from page ends the call and is returned as it is. A page that announces another without a
// cursor to it, or with one an earlier page gave, is an error. So is more to read after maxPages
// pages, 40 when zero: a *PageLimitError. A negative maxPages is refused before anything is sent.
func (r reads) QueryPages(ctx context.Context, query GraphQLQuery, maxPages int, page func(data json.RawMessage) (PageInfo, error)) error {
	return r.rest.QueryPages(ctx, query, maxPages, page)
}
