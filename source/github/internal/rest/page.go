package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxPageSize is the largest per_page GitHub answers. It answers a larger one with 100 items.
	maxPageSize     = 100
	defaultMaxPages = 40
)

// ListOptions says how a list is read. A list call reads every page or fails. A list that changes
// between two pages can miss or repeat an item; where GitHub gives a total_count, a number of items
// that does not match it fails the call. A call refuses a field below zero, and a PageSize above
// 100, before anything is sent.
type ListOptions struct {
	// PageSize is how many items one request asks for. Zero means 100.
	PageSize int
	// MaxPages is how many pages the call reads before it fails with a *PageLimitError. Zero means 40.
	// A list with a total_count that needs more pages fails on the first one.
	MaxPages int
}

func (o ListOptions) withDefaults() (ListOptions, error) {
	switch {
	case o.PageSize < 0 || o.PageSize > maxPageSize:
		return o, fmt.Errorf("github: the page size %d is not between 0 and %d", o.PageSize, maxPageSize)
	case o.MaxPages < 0:
		return o, fmt.Errorf("github: the page limit %d is negative", o.MaxPages)
	}

	if o.PageSize == 0 {
		o.PageSize = maxPageSize
	}

	if o.MaxPages == 0 {
		o.MaxPages = defaultMaxPages
	}

	return o, nil
}

// A Cap is the most entries GitHub covers in a list. GitHub ends the list there without saying so, so
// a list that reaches its Cap cannot be told from one that is cut: a call given a Cap fails it with an
// *IncompleteListError that holds the Limit, whatever else the pages show. The zero Cap is none.
type Cap struct {
	// Limit is how many entries GitHub covers.
	Limit int
	// Of is the path of the list whose entries the Limit counts, one GitHub answers with a
	// total_count, when they are not the items of the capped list itself. It holds no query.
	Of string
}

// check returns the error for the list at path when count, the entries the Limit counts, reaches it.
func (l Cap) check(path string, count int) error {
	if l.Limit > 0 && count >= l.Limit {
		return &IncompleteListError{Path: path, Limit: l.Limit}
	}

	return nil
}

// List reads every page of the list r names, one that GitHub answers as a JSON array. r.Path holds no
// page or per_page. An empty list is an empty slice that is not nil.
func List[T any](ctx context.Context, c *Client, r Request, opts ListOptions) ([]T, error) {
	return ListCapped[T](ctx, c, r, 0, opts)
}

// ListCapped is List for a list of which GitHub answers limit items at most, as Cap describes. It
// reads no page after the one that reaches the limit.
func ListCapped[T any](ctx context.Context, c *Client, r Request, limit int, opts ListOptions) ([]T, error) {
	path := requestPath(c.apiURL, r.Path)
	read := 0

	return paginate(ctx, c, r, opts, func(body []byte) ([]T, error) {
		items, err := decodeArray[T](path, body)
		if err != nil {
			return nil, err
		}

		read += len(items)
		if err := (Cap{Limit: limit}).check(path, read); err != nil {
			return nil, err
		}

		return items, nil
	})
}

// decodeArray returns the items of body, a page of the list at path.
func decodeArray[T any](path string, body []byte) ([]T, error) {
	var items []T
	if err := json.Unmarshal(body, &items); err != nil {
		return nil, fmt.Errorf("github: list %s: %w", path, err)
	}

	// null decodes without an error and leaves items nil, where [] does not.
	if items == nil {
		return nil, fmt.Errorf("github: list %s: the answer is null", path)
	}

	return items, nil
}

// ListWrapped is List for a list GitHub answers as an object that holds the items under key and their
// number under total_count, such as check_runs. It fails with an *IncompleteListError unless every
// page names the same total_count and the items read are that many.
func ListWrapped[T any](ctx context.Context, c *Client, r Request, key string, opts ListOptions) ([]T, error) {
	return ListWrappedCapped[T](ctx, c, r, key, Cap{}, opts)
}

// ListWrappedCapped is ListWrapped for a list with a Cap. The total_count of a page is held against a
// Limit that counts the items, before any other check of the page. The entries of an Of are counted
// after the list is read, since one added in between can push another out of the list.
func ListWrappedCapped[T any](ctx context.Context, c *Client, r Request, key string, limit Cap, opts ListOptions) ([]T, error) {
	if limit.Of == "" {
		items, _, err := listWrapped[T](ctx, c, r, key, "", limit, opts)

		return items, err
	}

	items, _, err := listWrapped[T](ctx, c, r, key, "", Cap{}, opts)

	// A list past its Cap can also show too few items or need too many pages. Neither error tells the
	// caller that reading it again cannot help.
	var (
		incomplete *IncompleteListError
		pages      *PageLimitError
	)
	if err != nil && !errors.As(err, &incomplete) && !errors.As(err, &pages) {
		return nil, err
	}

	count, countErr := readTotal(ctx, c, limit.Of)
	if countErr != nil {
		return nil, countErr
	}

	if err := limit.check(requestPath(c.apiURL, r.Path), count); err != nil {
		return nil, err
	}

	return items, err
}

// readTotal returns the total_count of the list at path.
func readTotal(ctx context.Context, c *Client, path string) (int, error) {
	resp, err := c.Read(ctx, Request{Method: http.MethodGet, Path: path, Query: url.Values{"per_page": {"1"}}})
	if err != nil {
		return 0, err
	}

	var answer map[string]json.RawMessage
	if err := json.Unmarshal(resp.Body, &answer); err != nil {
		return 0, fmt.Errorf("github: count %s: %w", path, err)
	}

	total, err := decodeTotal(answer)
	if err != nil {
		return 0, fmt.Errorf("github: count %s: %w", path, err)
	}

	return total, nil
}

// ListWrappedWith is ListWrapped for an answer that also holds a string under field, which describes
// the whole list, and returns it. It fails with an *IncompleteListError when a page holds another
// string than the first. An empty field reads none and returns "". It fails with a *PageLimitError on
// the first page when the total_count of that page needs more than MaxPages pages.
func ListWrappedWith[T any](ctx context.Context, c *Client, r Request, key, field string, opts ListOptions) ([]T, string, error) {
	return listWrapped[T](ctx, c, r, key, field, Cap{}, opts)
}

// listWrapped is ListWrappedWith for a list whose items limit counts.
func listWrapped[T any](ctx context.Context, c *Client, r Request, key, field string, limit Cap, opts ListOptions) ([]T, string, error) {
	path := requestPath(c.apiURL, r.Path)

	opts, err := opts.withDefaults()
	if err != nil {
		return nil, "", err
	}

	var total *int

	var value *string

	read := 0

	items, err := paginate(ctx, c, r, opts, func(body []byte) ([]T, error) {
		items, count, err := decodeWrapped[T](body, key)
		if err != nil {
			return nil, fmt.Errorf("github: list %s: %w", path, err)
		}

		if err := limit.check(path, count); err != nil {
			return nil, err
		}

		if total == nil {
			total = &count

			// Division, since MaxPages*PageSize can overflow.
			if (count-1)/opts.PageSize >= opts.MaxPages {
				return nil, &PageLimitError{Path: path, PageSize: opts.PageSize, MaxPages: opts.MaxPages}
			}
		}

		if count != *total {
			return nil, &IncompleteListError{Path: path, Want: *total, Got: count}
		}

		if field != "" {
			got, err := decodeString(body, field)
			if err != nil {
				return nil, fmt.Errorf("github: list %s: %w", path, err)
			}

			if value == nil {
				value = &got
			}

			if got != *value {
				return nil, &IncompleteListError{Path: path, Changed: field}
			}
		}

		read += len(items)

		return items, nil
	})
	if err != nil {
		return nil, "", err
	}

	if read != *total {
		return nil, "", &IncompleteListError{Path: path, Want: *total, Got: read}
	}

	if value == nil {
		return items, "", nil
	}

	return items, *value, nil
}

// decodeString returns the string under field of body, which it requires.
func decodeString(body []byte, field string) (string, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", err
	}

	var value *string
	if err := json.Unmarshal(answer[field], &value); err != nil || value == nil {
		return "", fmt.Errorf("the answer holds no %s", field)
	}

	return *value, nil
}

// decodeWrapped returns the items under key and the total_count of body, both of which it requires.
func decodeWrapped[T any](body []byte, key string) ([]T, int, error) {
	var answer map[string]json.RawMessage
	if err := json.Unmarshal(body, &answer); err != nil {
		return nil, 0, err
	}

	total, err := decodeTotal(answer)
	if err != nil {
		return nil, 0, err
	}

	raw, ok := answer[key]
	if !ok {
		return nil, 0, fmt.Errorf("the answer holds no %s", key)
	}

	var items []T
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, 0, fmt.Errorf("%s: %w", key, err)
	}

	if items == nil {
		return nil, 0, fmt.Errorf("%s is null", key)
	}

	return items, total, nil
}

// decodeTotal returns the total_count of answer, which it requires.
func decodeTotal(answer map[string]json.RawMessage) (int, error) {
	var total *int
	if err := json.Unmarshal(answer["total_count"], &total); err != nil || total == nil {
		return 0, errors.New("the answer holds no total_count")
	}

	return *total, nil
}

// Pages is List one page at a time: it yields the items of each page and sends the request of a page
// only when the caller asks for it. It yields an error once, with no items, and ends. More to read
// after the MaxPages pages of opts is such an error.
func Pages[T any](ctx context.Context, c *Client, r Request, opts ListOptions) iter.Seq2[[]T, error] {
	path := requestPath(c.apiURL, r.Path)

	return pages(ctx, c, r, opts, func(body []byte) ([]T, error) {
		return decodeArray[T](path, body)
	})
}

// paginate reads the pages of r and joins what decode returns for each.
func paginate[T any](ctx context.Context, c *Client, r Request, opts ListOptions, decode func([]byte) ([]T, error)) ([]T, error) {
	all := []T{}

	for items, err := range pages(ctx, c, r, opts, decode) {
		if err != nil {
			return nil, err
		}

		all = append(all, items...)
	}

	return all, nil
}

// pages reads the pages of r, from 1, and yields what decode returns for each. The URL of the next
// link is not requested: only its after parameter is taken from it, the cursor of a list GitHub refuses
// to read deep by page, and sent in place of page. A page that names no next one ends the
// list, whatever its size, since no such page is answered from the Cache. The page at MaxPages is read
// without the Cache: a next relation restored to a 304 there fails a list that has shrunk to fit.
func pages[T any](ctx context.Context, c *Client, r Request, opts ListOptions, decode func([]byte) ([]T, error)) iter.Seq2[[]T, error] {
	return func(yield func([]T, error) bool) {
		opts, err := opts.withDefaults()
		if err != nil {
			yield(nil, err)

			return
		}

		query := url.Values{}
		for key, values := range r.Query {
			query[key] = slices.Clone(values)
		}

		query.Set("per_page", strconv.Itoa(opts.PageSize))

		request := r
		request.Query = query
		request.paginated = true

		after := ""

		for page := 1; page <= opts.MaxPages; page++ {
			if after == "" {
				query.Del("after")
				query.Set("page", strconv.Itoa(page))
			} else {
				query.Del("page")
				query.Set("after", after)
			}

			request.uncached = page == opts.MaxPages

			resp, err := c.Read(ctx, request)
			if err != nil {
				yield(nil, err)

				return
			}

			items, err := decode(resp.Body)
			if err != nil {
				yield(nil, err)

				return
			}

			next, more := nextLink(resp.Header.Values("Link"))
			if !yield(items, nil) || !more {
				return
			}

			after = cursor(next)
		}

		yield(nil, &PageLimitError{Path: requestPath(c.apiURL, r.Path), PageSize: opts.PageSize, MaxPages: opts.MaxPages})
	}
}

// cursor returns the after parameter of the URL next, or "" when it holds none or does not parse.
func cursor(next string) string {
	u, err := url.Parse(next)
	if err != nil {
		return ""
	}

	return u.Query().Get("after")
}

// hasNext reports whether a link of the values of a Link header has the relation next.
func hasNext(values []string) bool {
	_, ok := nextLink(values)

	return ok
}

// nextLink returns the URL, between angle brackets, of the first link of the values of a Link header
// that has the relation next.
func nextLink(values []string) (string, bool) {
	for _, value := range values {
		for _, link := range strings.Split(value, "<")[1:] {
			target, params, _ := strings.Cut(link, ">")

			for param := range strings.SplitSeq(params, ";") {
				name, relations, _ := strings.Cut(param, "=")
				if !strings.EqualFold(strings.TrimSpace(name), "rel") {
					continue
				}

				// The comma that separates the next link is part of the last parameter.
				for relation := range strings.FieldsSeq(strings.Trim(relations, " \t,\"")) {
					if strings.EqualFold(relation, "next") {
						return target, true
					}
				}
			}
		}
	}

	return "", false
}
