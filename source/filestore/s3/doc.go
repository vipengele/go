// Package s3 adapts an S3-compatible object store, Cloudflare R2 included, to the Store of
// go.vipengele.org/filestore. It sends its requests through an *httpclient.Client and signs them
// with AWS Signature Version 4 itself, so it depends on no cloud SDK.
package s3
