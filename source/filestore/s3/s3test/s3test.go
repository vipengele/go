// Package s3test is a fake S3-compatible object store for tests: an HTTP server on the loopback
// interface that holds its objects in memory.
//
// It answers GET, PUT and DELETE of an object, ListObjectsV2 and the creation of a bucket, with
// path-style addressing (/bucket/key) or virtual-host-style (a Host of bucket.address, for a client
// that dials the server's address for it). Like S3 it refuses a request that is not signed with its
// credentials by AWS Signature Version 4, whose X-Amz-Date is more than 15 minutes from its clock,
// or whose X-Amz-Content-Sha256 is not the hash of its body. A key is taken as sent: "//", "." and
// ".." are part of it.
package s3test

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock"
	"go.vipengele.org/filestore/s3/internal/sigv4"
)

// What a client of the Server is configured with.
const (
	Region          = "us-east-1"
	Bucket          = "filestore"
	AccessKeyID     = "test-access-key-id"
	SecretAccessKey = "test-secret-access-key" // #nosec G101 -- a credential of the fake alone
)

const (
	maxSkew = 15 * time.Minute
	// maxKeys is the most names one page of a listing holds, as on S3.
	maxKeys = 1000
	xmlns   = "http://s3.amazonaws.com/doc/2006-03-01/"
)

// Server is the fake store. It starts with the empty bucket [Bucket] and is safe for concurrent use.
type Server struct {
	url          string
	clock        clock.Clock
	pageSize     int
	sessionToken string

	mu        sync.Mutex
	buckets   map[string]map[string]object
	intercept func(http.ResponseWriter, *http.Request) bool
}

type object struct {
	content  []byte
	etag     string
	modified time.Time
}

// Option configures the Server that [Start] runs.
type Option func(*Server)

// WithClock sets the clock that X-Amz-Date is compared with and that stamps LastModified, in place
// of clock.System. A client that signs with an injected clock needs the Server to share it.
func WithClock(c clock.Clock) Option {
	return func(s *Server) { s.clock = c }
}

// WithPageSize caps the names in one page of a listing at n, which is at least 1, whatever the
// request's max-keys asks for.
func WithPageSize(n int) Option {
	return func(s *Server) { s.pageSize = n }
}

// WithSessionToken makes the credentials temporary ones: a request must carry token in a signed
// X-Amz-Security-Token header.
func WithSessionToken(token string) Option {
	return func(s *Server) { s.sessionToken = token }
}

// Start runs a Server until the test's cleanup.
func Start(t testing.TB, opts ...Option) *Server {
	t.Helper()
	s := &Server{
		clock:    clock.System(),
		pageSize: maxKeys,
		buckets:  map[string]map[string]object{Bucket: {}},
	}
	for _, opt := range opts {
		opt(s)
	}
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	s.url = srv.URL
	return s
}

// URL returns the endpoint of the Server, such as "http://127.0.0.1:41234".
func (s *Server) URL() string { return s.url }

// Put stores a copy of content under key in [Bucket]. The object's ETag depends on its content
// alone.
func (s *Server) Put(key string, content []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buckets[Bucket][key] = s.newObject(content)
}

// Delete removes key from [Bucket]; an absent key is ignored.
func (s *Server) Delete(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.buckets[Bucket], key)
}

// Intercept sets f to see every request before the Server does, its signature unchecked. When f
// returns true it has answered the request and the Server does nothing more; when it returns false
// it has written nothing and read none of the body. f runs on the request's goroutine, so it must
// be safe for concurrent use. A nil f removes the interceptor.
func (s *Server) Intercept(f func(w http.ResponseWriter, r *http.Request) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.intercept = f
}

// ServeHTTP implements http.Handler.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	intercept := s.intercept
	s.mu.Unlock()
	if intercept != nil && intercept(w, r) {
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, "IncompleteBody", err.Error())
		return
	}
	if !s.authorised(w, r, body) {
		return
	}

	s.mu.Lock()
	bucket, key := s.target(r)
	objects, exists := s.buckets[bucket]
	if r.Method == http.MethodPut && bucket != "" && key == "" && r.URL.RawQuery == "" {
		if !exists {
			s.buckets[bucket] = map[string]object{}
		}
		s.mu.Unlock()
		if exists {
			writeError(w, http.StatusConflict, "BucketAlreadyOwnedByYou", "the bucket exists")
		}
		return
	}
	s.mu.Unlock()

	switch {
	case !exists:
		writeError(w, http.StatusNotFound, "NoSuchBucket", "the specified bucket does not exist")
	case key == "" && r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		s.list(w, r, bucket, objects)
	case key != "" && r.Method == http.MethodGet:
		s.get(w, r, key, objects)
	case key != "" && r.Method == http.MethodPut && r.Header.Get("X-Amz-Copy-Source") == "":
		s.mu.Lock()
		o := s.newObject(body)
		objects[key] = o
		s.mu.Unlock()
		w.Header().Set("ETag", o.etag)
	case key != "" && r.Method == http.MethodDelete:
		s.mu.Lock()
		delete(objects, key)
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	default:
		writeError(w, http.StatusNotImplemented, "NotImplemented", "the fake does not implement this request")
	}
}

// authorised reports whether r is signed, timely and matches its body, and answers it when not.
func (s *Server) authorised(w http.ResponseWriter, r *http.Request, body []byte) bool {
	creds := sigv4.Credentials{
		AccessKeyID:     AccessKeyID,
		SecretAccessKey: SecretAccessKey,
		SessionToken:    s.sessionToken,
	}
	if err := sigv4.Verify(r, creds, Region); err != nil {
		writeError(w, http.StatusForbidden, "SignatureDoesNotMatch", err.Error())
		return false
	}
	// Verify has parsed the header, so it is well formed.
	at, _ := time.Parse("20060102T150405Z", r.Header.Get("X-Amz-Date"))
	if s.clock.Now().Sub(at).Abs() > maxSkew {
		writeError(w, http.StatusForbidden, "RequestTimeTooSkewed",
			"the difference between the request time and the current time is too large")
		return false
	}
	if r.Header.Get("X-Amz-Content-Sha256") != sigv4.PayloadHash(body) {
		writeError(w, http.StatusBadRequest, "XAmzContentSHA256Mismatch",
			"the x-amz-content-sha256 header does not match the body")
		return false
	}
	return true
}

// target returns the bucket and the key that r names. The caller holds s.mu.
func (s *Server) target(r *http.Request) (bucket, key string) {
	path := strings.TrimPrefix(r.URL.Path, "/")
	if label, _, ok := strings.Cut(r.Host, "."); ok {
		if _, virtual := s.buckets[label]; virtual {
			return label, path
		}
	}
	bucket, key, _ = strings.Cut(path, "/")
	return bucket, key
}

// newObject returns an object holding a copy of content.
func (s *Server) newObject(content []byte) object {
	sum := sha256.Sum256(content)
	return object{
		content:  slices.Clone(content),
		etag:     `"` + hex.EncodeToString(sum[:16]) + `"`,
		modified: s.clock.Now().UTC(),
	}
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, key string, objects map[string]object) {
	s.mu.Lock()
	o, ok := objects[key]
	s.mu.Unlock()
	if !ok {
		writeXML(w, http.StatusNotFound, errorResult{Code: "NoSuchKey", Message: "the specified key does not exist", Key: key})
		return
	}
	w.Header().Set("ETag", o.etag)
	if r.Header.Get("If-None-Match") == o.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Length", strconv.Itoa(len(o.content)))
	w.Header().Set("Last-Modified", o.modified.Format(http.TimeFormat))
	_, _ = io.Copy(w, bytes.NewReader(o.content))
}

type listResult struct {
	XMLName               xml.Name      `xml:"ListBucketResult"`
	Xmlns                 string        `xml:"xmlns,attr"`
	Name                  string        `xml:"Name"`
	Prefix                string        `xml:"Prefix"`
	KeyCount              int           `xml:"KeyCount"`
	MaxKeys               int           `xml:"MaxKeys"`
	EncodingType          string        `xml:"EncodingType,omitempty"`
	IsTruncated           bool          `xml:"IsTruncated"`
	ContinuationToken     string        `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string        `xml:"NextContinuationToken,omitempty"`
	Contents              []listContent `xml:"Contents"`
}

type listContent struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int    `xml:"Size"`
	StorageClass string `xml:"StorageClass"`
}

// list answers ListObjectsV2. A continuation token holds the last key of the page before it, so a
// listing that spans a change neither repeats a key nor skips one that stays.
func (s *Server) list(w http.ResponseWriter, r *http.Request, bucket string, objects map[string]object) {
	query := r.URL.Query()
	invalid := func(message string) {
		writeError(w, http.StatusBadRequest, "InvalidArgument", message)
	}

	if query.Get("delimiter") != "" || query.Get("start-after") != "" {
		writeError(w, http.StatusNotImplemented, "NotImplemented", "the fake does not implement delimiter or start-after")
		return
	}

	limit := maxKeys
	if query.Has("max-keys") {
		n, err := strconv.Atoi(query.Get("max-keys"))
		if err != nil || n < 0 {
			invalid("max-keys is not a non-negative integer")
			return
		}
		limit = min(n, maxKeys)
	}

	encode := func(v string) string { return v }
	switch query.Get("encoding-type") {
	case "":
	case "url":
		// S3 encodes a space as "+" and leaves "/" as it is.
		encode = func(v string) string { return strings.ReplaceAll(url.QueryEscape(v), "%2F", "/") }
	default:
		invalid("encoding-type is not url")
		return
	}

	token := query.Get("continuation-token")
	after, err := base64.StdEncoding.DecodeString(token)
	if err != nil || (query.Has("continuation-token") && token == "") {
		invalid("the continuation token is incorrect")
		return
	}

	prefix := query.Get("prefix")
	result := listResult{
		Xmlns:             xmlns,
		Name:              bucket,
		Prefix:            encode(prefix),
		MaxKeys:           limit,
		EncodingType:      query.Get("encoding-type"),
		ContinuationToken: token,
	}

	s.mu.Lock()
	var keys []string
	for key := range objects {
		if strings.HasPrefix(key, prefix) && (token == "" || key > string(after)) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	if size := min(limit, s.pageSize); size < len(keys) {
		keys = keys[:size]
		if size > 0 {
			result.IsTruncated = true
			result.NextContinuationToken = base64.StdEncoding.EncodeToString([]byte(keys[size-1]))
		}
	}
	for _, key := range keys {
		o := objects[key]
		result.Contents = append(result.Contents, listContent{
			Key:          encode(key),
			LastModified: o.modified.Format("2006-01-02T15:04:05.000Z"),
			ETag:         o.etag,
			Size:         len(o.content),
			StorageClass: "STANDARD",
		})
	}
	s.mu.Unlock()

	result.KeyCount = len(result.Contents)
	writeXML(w, http.StatusOK, result)
}

type errorResult struct {
	XMLName xml.Name `xml:"Error"`
	Code    string   `xml:"Code"`
	Message string   `xml:"Message"`
	Key     string   `xml:"Key,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeXML(w, status, errorResult{Code: code, Message: message})
}

func writeXML(w http.ResponseWriter, status int, v any) {
	body := bytes.NewBufferString(xml.Header)
	// Every v is a struct of this package that encodes.
	_ = xml.NewEncoder(body).Encode(v)
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	// A failed write means the client has gone, which its own side of the test reports.
	_, _ = io.Copy(w, body)
}
