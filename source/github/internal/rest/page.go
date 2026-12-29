package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

const (
	// maxPageSize is the largest per_page GitHub answers. It answers a larger one with 100 items, which
	// without a Link header reads as a short page, the end of the list.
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

// List reads every page of the list r names, one that GitHub answers as a JSON array. r.Path holds no
// page or per_page. An empty list is an empty slice that is not nil.
func List[T any](ctx context.Context, c *Client, r Request, opts ListOptions) ([]T, error) {
	path := requestPath(c.apiURL, r.Path)

	return paginate(ctx, c, r, opts, func(body []byte) ([]T, error) {
		var items []T
		if err := json.Unmarshal(body, &items); err != nil {
			return nil, fmt.Errorf("github: list %s: %w", path, err)
		}

		// null decodes without an error and leaves items nil, where [] does not.
		if items == nil {
			return nil, fmt.Errorf("github: list %s: the answer is null", path)
		}

		return items, nil
	})
}

// ListWrapped is List for a list GitHub answers as an object that holds the items under key and their
// number under total_count, such as check_runs. It fails with an *IncompleteListError unless every
// page names the same total_count and the items read are that many.
func ListWrapped[T any](ctx context.Context, c *Client, r Request, key string, opts ListOptions) ([]T, error) {
	items, _, err := ListWrappedWith[T](ctx, c, r, key, "", opts)

	return items, err
}

// ListWrappedWith is ListWrapped for an answer that also holds a string under field, which describes
// the whole list, and returns it. It fails with an *IncompleteListError when a page holds another
// string than the first. An empty field reads none and returns "". It fails with a *PageLimitError on
// the first page when the total_count of that page needs more than MaxPages pages.
func ListWrappedWith[T any](ctx context.Context, c *Client, r Request, key, field string, opts ListOptions) ([]T, string, error) {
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

		if total == nil {
			total = &count

			// Division, since MaxPages*PageSize can overflow.
			if count > 0 && (count-1)/opts.PageSize >= opts.MaxPages {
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

	var total *int
	if err := json.Unmarshal(answer["total_count"], &total); err != nil || total == nil {
		return nil, 0, errors.New("the answer holds no total_count")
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

	return items, *total, nil
}

// paginate reads the pages of r, from 1, and joins what decode returns for each. The Link header says
// only whether there is a next page: its URL is not followed.
func paginate[T any](ctx context.Context, c *Client, r Request, opts ListOptions, decode func([]byte) ([]T, error)) ([]T, error) {
	opts, err := opts.withDefaults()
	if err != nil {
		return nil, err
	}

	query := url.Values{}
	for key, values := range r.Query {
		query[key] = slices.Clone(values)
	}

	query.Set("per_page", strconv.Itoa(opts.PageSize))
	r.Query = query

	all := []T{}

	for page := 1; page <= opts.MaxPages; page++ {
		query.Set("page", strconv.Itoa(page))

		resp, err := c.Read(ctx, r)
		if err != nil {
			return nil, err
		}

		items, err := decode(resp.Body)
		if err != nil {
			return nil, err
		}

		all = append(all, items...)

		// Without a Link header, only a page that is not full ends the list.
		links := resp.Header.Values("Link")
		if len(links) == 0 && len(items) < opts.PageSize || len(links) > 0 && !hasNext(links) {
			return all, nil
		}
	}

	return nil, &PageLimitError{Path: requestPath(c.apiURL, r.Path), PageSize: opts.PageSize, MaxPages: opts.MaxPages}
}

// hasNext reports whether a link of the values of a Link header has the relation next. The URL of a
// link, between angle brackets, is not looked at.
func hasNext(values []string) bool {
	for _, value := range values {
		for _, link := range strings.Split(value, "<")[1:] {
			_, params, _ := strings.Cut(link, ">")

			for param := range strings.SplitSeq(params, ";") {
				name, relations, _ := strings.Cut(param, "=")
				if !strings.EqualFold(strings.TrimSpace(name), "rel") {
					continue
				}

				// The comma that separates the next link is part of the last parameter.
				for relation := range strings.FieldsSeq(strings.Trim(relations, " \t,\"")) {
					if strings.EqualFold(relation, "next") {
						return true
					}
				}
			}
		}
	}

	return false
}
