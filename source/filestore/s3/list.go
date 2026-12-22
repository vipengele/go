package s3

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
)

// listPage is one page of a ListObjectsV2 answer. XMLName makes a 200 that is not a listing an
// error: read as an empty one, it would have a Cache revoke every file under the prefix.
type listPage struct {
	XMLName               xml.Name `xml:"ListBucketResult"`
	EncodingType          string   `xml:"EncodingType"`
	IsTruncated           bool     `xml:"IsTruncated"`
	NextContinuationToken string   `xml:"NextContinuationToken"`
	Contents              []struct {
		Key string `xml:"Key"`
	} `xml:"Contents"`
}

// List implements filestore.Store, reading every page of the listing. A failed page fails the
// whole listing.
func (s *Store) List(ctx context.Context, prefix string) ([]string, error) {
	// A key can hold characters XML cannot carry, so the keys are asked for URL-encoded.
	query := url.Values{"list-type": {"2"}, "encoding-type": {"url"}}
	if prefix != "" {
		query.Set("prefix", prefix)
	}

	names := []string{}
	for {
		page, err := s.listPage(ctx, query)
		if err != nil {
			return nil, fmt.Errorf("filestore/s3: list %q: %w", prefix, err)
		}
		for _, c := range page.Contents {
			key := c.Key
			// A server that ignores encoding-type answers with the keys as they are.
			if page.EncodingType == "url" {
				if key, err = url.QueryUnescape(key); err != nil {
					return nil, fmt.Errorf("filestore/s3: list %q: %w", prefix, err)
				}
			}
			names = append(names, key)
		}
		if !page.IsTruncated {
			break
		}
		// Without a token the next request reads the first page again, without end.
		if page.NextContinuationToken == "" {
			return nil, fmt.Errorf("filestore/s3: list %q: %w", prefix,
				errors.New("the page is truncated and has no continuation token"))
		}
		query.Set("continuation-token", page.NextContinuationToken)
	}
	slices.Sort(names)
	return names, nil
}

func (s *Store) listPage(ctx context.Context, query url.Values) (listPage, error) {
	u := s.bucket
	// The path of a bucket in the host is "/".
	if u.Path == "" {
		u.Path = "/"
	}
	u.RawQuery = query.Encode()

	resp, err := s.get(u).Response(ctx)
	if err != nil {
		return listPage{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return listPage{}, fmt.Errorf("status %d %s", resp.StatusCode, errorCode(resp.Body))
	}
	var page listPage
	if err := xml.NewDecoder(resp.Body).Decode(&page); err != nil {
		return listPage{}, err
	}
	return page, nil
}
