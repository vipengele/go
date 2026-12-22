package s3_test

// The TestServer* tests run the store against a real S3-compatible server, which checks the
// signatures with code of its own. They run when S3_TEST_ENDPOINT, S3_TEST_BUCKET,
// S3_TEST_ACCESS_KEY and S3_TEST_SECRET_KEY are all set, and skip otherwise.
// testdata/compose.yaml starts such a server.

import (
	"bytes"
	"context"
	"crypto/rand"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"go.vipengele.org/filestore"
	"go.vipengele.org/filestore/s3"
	"go.vipengele.org/filestore/s3/internal/sigv4"
	"go.vipengele.org/filestore/storetest"
)

const serverRegion = "us-east-1"

type serverEnv struct {
	endpoint, bucket, accessKey, secretKey string
}

func requireServer(t *testing.T) serverEnv {
	t.Helper()
	env := serverEnv{
		endpoint:  os.Getenv("S3_TEST_ENDPOINT"),
		bucket:    os.Getenv("S3_TEST_BUCKET"),
		accessKey: os.Getenv("S3_TEST_ACCESS_KEY"),
		secretKey: os.Getenv("S3_TEST_SECRET_KEY"),
	}
	if env.endpoint == "" || env.bucket == "" || env.accessKey == "" || env.secretKey == "" {
		t.Skip("S3_TEST_ENDPOINT, S3_TEST_BUCKET, S3_TEST_ACCESS_KEY and S3_TEST_SECRET_KEY are not all set")
	}
	return env
}

func (e serverEnv) store(t *testing.T, bucket, secretKey string) *s3.Store {
	t.Helper()
	cfg := s3.Config{Endpoint: e.endpoint, Region: serverRegion, Bucket: bucket, PathStyle: true}
	return newStore(t, newClient(t), cfg, s3.WithCredentials(e.accessKey, secretKey, ""))
}

// serverWriter changes the objects of one bucket of the server.
type serverWriter struct {
	t      *testing.T
	env    serverEnv
	bucket string
}

// newBucket returns a Store and a writer over an empty bucket of its own, named after
// S3_TEST_BUCKET with a random suffix, so that neither an earlier run nor a concurrent one shares
// its objects. The bucket is removed when the test ends.
func (e serverEnv) newBucket(t *testing.T) (*s3.Store, serverWriter) {
	t.Helper()
	w := serverWriter{t: t, env: e, bucket: e.bucket + "-" + strings.ToLower(rand.Text()[:10])}
	store := e.store(t, w.bucket, e.secretKey)
	w.send(t.Context(), http.MethodPut, "", nil)
	t.Cleanup(func() {
		// The test's own context is cancelled by the time a cleanup runs.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
		defer cancel()
		names, err := store.List(ctx, "")
		if err != nil {
			t.Error(err)
			return
		}
		for _, name := range names {
			w.send(ctx, http.MethodDelete, name, nil)
		}
		w.send(ctx, http.MethodDelete, "", nil)
	})
	return store, w
}

func (w serverWriter) Put(name string, content []byte) {
	w.t.Helper()
	w.send(w.t.Context(), http.MethodPut, name, content)
}

func (w serverWriter) Delete(name string) {
	w.t.Helper()
	w.send(w.t.Context(), http.MethodDelete, name, nil)
}

// send makes a signed request for the object name of the bucket, or for the bucket itself when
// name is empty, and fails the test on any answer but a success.
func (w serverWriter) send(ctx context.Context, method, name string, body []byte) {
	w.t.Helper()
	u, err := url.Parse(w.env.endpoint)
	if err != nil {
		w.t.Fatal(err)
	}
	u.Path = strings.TrimRight(u.Path, "/") + "/" + w.bucket
	if name != "" {
		u.Path += "/" + name
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	creds := sigv4.Credentials{AccessKeyID: w.env.accessKey, SecretAccessKey: w.env.secretKey}
	if err := sigv4.Sign(req, creds, serverRegion, sigv4.PayloadHash(body), time.Now()); err != nil {
		w.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		answer, _ := io.ReadAll(resp.Body)
		w.t.Fatalf("%s %q in bucket %s: status %d %s", method, name, w.bucket, resp.StatusCode, answer)
	}
}

func TestServerConformance(t *testing.T) {
	env := requireServer(t)
	storetest.Run(t, func(t *testing.T) (filestore.Store, storetest.Writer) {
		store, w := env.newBucket(t)
		return store, w
	})
}

func TestServerCache(t *testing.T) {
	store, w := requireServer(t).newBucket(t)
	testCache(t, store, w)
}

// Without this, a server that ignores signatures would pass every other test here.
func TestServerRefusesAWrongSecret(t *testing.T) {
	env := requireServer(t)
	_, w := env.newBucket(t)
	w.Put("a", []byte("one"))
	store := env.store(t, w.bucket, env.secretKey+"-wrong")

	_, err := store.Read(t.Context(), "a", "")
	if err == nil || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Errorf("Read err = %v, want SignatureDoesNotMatch", err)
	}
	if _, err := store.List(t.Context(), ""); err == nil || !strings.Contains(err.Error(), "SignatureDoesNotMatch") {
		t.Errorf("List err = %v, want SignatureDoesNotMatch", err)
	}
}
