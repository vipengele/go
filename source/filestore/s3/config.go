package s3

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// Config says where the files of a Store are. It holds no credential: see WithCredentials.
type Config struct {
	// Endpoint is the absolute http or https URL of the object store, such as
	// "https://s3.eu-west-1.amazonaws.com" or "https://<account>.r2.cloudflarestorage.com". It
	// carries no userinfo, query or fragment.
	Endpoint string `config:"endpoint" doc:"http or https URL of the S3-compatible object store."`

	// Region is the region requests are signed for; Cloudflare R2 takes "auto".
	Region string `config:"region" doc:"Region requests are signed for; auto for Cloudflare R2."`

	// Bucket is the bucket holding the files.
	Bucket string `config:"bucket" doc:"Bucket holding the files."`

	// PathStyle addresses the bucket in the path (endpoint/bucket/key) instead of in the host
	// (bucket.endpoint/key). Self-hosted servers and Cloudflare R2 accept it.
	PathStyle bool `config:"path_style" doc:"Address the bucket in the URL path instead of the host name."`
}

// Validate reports an Endpoint that is not an absolute http or https URL without userinfo, query
// and fragment, an empty Region, and a Bucket that is empty or holds "/".
func (c Config) Validate() error {
	var errs []error
	// The error never quotes the Endpoint, whose userinfo can hold a secret.
	u, err := url.Parse(c.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || strings.Contains(c.Endpoint, "#") {
		errs = append(errs, errors.New("filestore/s3: endpoint is not an http or https URL without userinfo, query and fragment"))
	}
	if c.Region == "" {
		errs = append(errs, errors.New("filestore/s3: region is empty"))
	}
	if c.Bucket == "" || strings.Contains(c.Bucket, "/") {
		errs = append(errs, fmt.Errorf("filestore/s3: bucket %q is empty or holds a slash", c.Bucket))
	}
	return errors.Join(errs...)
}
