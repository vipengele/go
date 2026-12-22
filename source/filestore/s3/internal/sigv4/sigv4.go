// Package sigv4 signs requests to an S3-compatible object store with AWS Signature Version 4, the
// payload in a single chunk and the signature in the Authorization header, and verifies such a
// signature on the server side.
//
// The canonical form is S3's, which differs from the other AWS services': a path is encoded once
// and never normalised, so "a//b", "." and ".." stay as they are.
package sigv4

import (
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// EmptyPayloadHash is the hex SHA-256 of an empty payload, the payload hash of a request with no
// body.
const EmptyPayloadHash = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

const (
	algorithm  = "AWS4-HMAC-SHA256"
	service    = "s3"
	terminator = "aws4_request"

	timeFormat = "20060102T150405Z"
	dateFormat = "20060102"

	dateHeader          = "X-Amz-Date"
	contentSHA256Header = "X-Amz-Content-Sha256"
	securityTokenHeader = "X-Amz-Security-Token" // #nosec G101 -- a header name, not a credential
)

// Credentials are what a request is signed with. Formatting or marshalling them writes no field.
type Credentials struct {
	AccessKeyID     string `json:"-"`
	SecretAccessKey string `json:"-"`
	// SessionToken is set for temporary credentials only.
	SessionToken string `json:"-"`
}

// Format writes a placeholder under every verb.
func (Credentials) Format(f fmt.State, _ rune) {
	_, _ = f.Write([]byte("[REDACTED:credential]"))
}

// PayloadHash returns the hex SHA-256 of payload.
func PayloadHash(payload []byte) string {
	sum := sha256.Sum256(payload)

	return hex.EncodeToString(sum[:])
}

// Sign signs req in place for region at time at. payloadHash is the hex SHA-256 of the body req
// sends: EmptyPayloadHash without one, PayloadHash of the body otherwise. Signing a signed request
// again replaces its signature.
//
// Sign sets the X-Amz-Date, X-Amz-Content-Sha256 and Authorization headers, and the
// X-Amz-Security-Token header when creds has a session token, which it otherwise removes. It
// rewrites the URL's RawPath and RawQuery in canonical form, so the request target sent is the one
// signed. The URL and the header map are changed in place: a caller that must keep its request,
// such as an http.RoundTripper, signs a clone.
//
// The signature covers the method, the path, the query, the host, the payload hash, every x-amz-*
// header, and the Content-Md5, Content-Type, Date and Range headers when they are set. These must
// be final when Sign is called. Any other header can be set or changed afterwards, as an HTTP
// client and a proxy do with User-Agent, Accept-Encoding or the tracing headers.
//
// Sign refuses a request whose Host differs from its URL's, because which of the two is sent
// depends on the client.
func Sign(req *http.Request, creds Credentials, region, payloadHash string, at time.Time) error {
	if req.Host != "" && req.Host != req.URL.Host {
		return errors.New("sigv4: the request's Host differs from its URL's")
	}

	query, err := canonicalQuery(req.URL.RawQuery)
	if err != nil {
		return err
	}

	if !strings.HasPrefix(req.URL.Path, "/") {
		req.URL.Path = "/" + req.URL.Path
	}

	req.URL.RawPath = uriEncode(req.URL.Path, true)
	req.URL.RawQuery = query

	if req.Header == nil {
		req.Header = http.Header{}
	}

	at = at.UTC()
	req.Header.Set(dateHeader, at.Format(timeFormat))
	req.Header.Set(contentSHA256Header, payloadHash)

	if creds.SessionToken != "" {
		req.Header.Set(securityTokenHeader, creds.SessionToken)
	} else {
		req.Header.Del(securityTokenHeader)
	}

	signedHeaders := []string{"host"}

	for key, values := range req.Header {
		if name := strings.ToLower(key); len(values) > 0 && isSigned(name) {
			signedHeaders = append(signedHeaders, name)
		}
	}

	slices.Sort(signedHeaders)

	canonical := canonicalRequest(req, req.URL.Host, query, signedHeaders, payloadHash)

	req.Header.Set("Authorization", algorithm+
		" Credential="+creds.AccessKeyID+"/"+scope(at, region)+
		",SignedHeaders="+strings.Join(signedHeaders, ";")+
		",Signature="+hex.EncodeToString(signature(canonical, creds.SecretAccessKey, region, at)))

	return nil
}

// Verify reports whether a request a server received carries a valid signature by creds for
// region, returning an error that says what is wrong when it does not. It recomputes the signature
// over the headers the request lists as signed, which must include the host and every x-amz-*
// header, as S3 requires.
//
// It checks the signature alone: the caller compares the X-Amz-Date header with its clock, and the
// X-Amz-Content-Sha256 header with the body.
func Verify(req *http.Request, creds Credentials, region string) error {
	fields, ok := strings.CutPrefix(req.Header.Get("Authorization"), algorithm+" ")
	if !ok {
		return errors.New("sigv4: the request has no " + algorithm + " Authorization header")
	}

	var credential, signedList, signatureHex string

	for field := range strings.SplitSeq(fields, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(field), "=")

		switch name {
		case "Credential":
			credential = value
		case "SignedHeaders":
			signedList = value
		case "Signature":
			signatureHex = value
		}
	}

	at, err := time.Parse(timeFormat, req.Header.Get(dateHeader))
	if err != nil {
		return errors.New("sigv4: the X-Amz-Date header is missing or malformed")
	}

	if credential != creds.AccessKeyID+"/"+scope(at, region) {
		return errors.New("sigv4: the credential is not the expected access key, date, region and service")
	}

	if !hmac.Equal([]byte(req.Header.Get(securityTokenHeader)), []byte(creds.SessionToken)) {
		return errors.New("sigv4: the session token is not the expected one")
	}

	signedHeaders := strings.Split(signedList, ";")
	if !slices.IsSorted(signedHeaders) {
		return errors.New("sigv4: the signed headers are not sorted")
	}

	if !slices.Contains(signedHeaders, "host") {
		return errors.New("sigv4: the host is not signed")
	}

	for key := range req.Header {
		if name := strings.ToLower(key); strings.HasPrefix(name, "x-amz-") && !slices.Contains(signedHeaders, name) {
			return fmt.Errorf("sigv4: the header %q is not signed", name)
		}
	}

	query, err := canonicalQuery(req.URL.RawQuery)
	if err != nil {
		return err
	}

	got, err := hex.DecodeString(signatureHex)
	if err != nil {
		return errors.New("sigv4: the signature is not hexadecimal")
	}

	canonical := canonicalRequest(req, req.Host, query, signedHeaders, req.Header.Get(contentSHA256Header))
	if !hmac.Equal(got, signature(canonical, creds.SecretAccessKey, region, at)) {
		return errors.New("sigv4: the signature does not match")
	}

	return nil
}

// isSigned reports whether Sign covers the header with the lower-case name. The list holds only
// headers that neither net/http nor httpclient sets or changes after a request is signed: one that
// changes on the way invalidates the signature.
func isSigned(name string) bool {
	switch name {
	case "content-md5", "content-type", "date", "range":
		return true
	default:
		return strings.HasPrefix(name, "x-amz-")
	}
}

// canonicalRequest returns the text whose hash is signed. signedHeaders holds lower-case names in
// order; host is passed apart because net/http keeps it out of the header map.
func canonicalRequest(req *http.Request, host, query string, signedHeaders []string, payloadHash string) string {
	var b strings.Builder

	b.WriteString(req.Method + "\n" + uriEncode(req.URL.Path, true) + "\n" + query + "\n")

	for _, name := range signedHeaders {
		values := []string{host}
		if name != "host" {
			values = slices.Clone(req.Header.Values(name))
		}

		for i, value := range values {
			values[i] = canonicalValue(value)
		}

		b.WriteString(name + ":" + strings.Join(values, ",") + "\n")
	}

	b.WriteString("\n" + strings.Join(signedHeaders, ";") + "\n" + payloadHash)

	return b.String()
}

// canonicalValue trims a header value and collapses each run of spaces inside it to one.
func canonicalValue(value string) string {
	value = strings.Trim(value, " \t")
	for strings.Contains(value, "  ") {
		value = strings.ReplaceAll(value, "  ", " ")
	}

	return value
}

// canonicalQuery returns rawQuery with its keys and values encoded and its pairs sorted by encoded
// key, then by encoded value. A key without a value gets an empty one. The pairs are sorted before
// they are joined: "=" sorts after "-", so sorting "key=value" texts puts "a-b" before "a".
func canonicalQuery(rawQuery string) (string, error) {
	values, err := url.ParseQuery(rawQuery)
	if err != nil {
		return "", errors.New("sigv4: the request's query is malformed")
	}

	var pairs [][2]string

	for key, list := range values {
		for _, value := range list {
			pairs = append(pairs, [2]string{uriEncode(key, false), uriEncode(value, false)})
		}
	}

	slices.SortFunc(pairs, func(a, b [2]string) int {
		return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
	})

	encoded := make([]string, len(pairs))
	for i, pair := range pairs {
		encoded[i] = pair[0] + "=" + pair[1]
	}

	return strings.Join(encoded, "&"), nil
}

// uriEncode percent-encodes every byte of s outside the unreserved set of RFC 3986, a space as %20
// and never "+", and "/" too unless keepSlash is set. url.PathEscape and url.QueryEscape leave or
// encode other bytes, which S3 answers with a signature mismatch.
func uriEncode(s string, keepSlash bool) string {
	const upperHex = "0123456789ABCDEF"

	var b strings.Builder

	for i := range len(s) {
		c := s[i]

		switch {
		case 'A' <= c && c <= 'Z', 'a' <= c && c <= 'z', '0' <= c && c <= '9',
			c == '-', c == '.', c == '_', c == '~', c == '/' && keepSlash:
			b.WriteByte(c)
		default:
			b.Write([]byte{'%', upperHex[c>>4], upperHex[c&0xF]})
		}
	}

	return b.String()
}

// scope returns the credential scope a signing key is valid for.
func scope(at time.Time, region string) string {
	return strings.Join([]string{at.Format(dateFormat), region, service, terminator}, "/")
}

// signature returns the signature of a canonical request, under the key derived from secret for
// the scope.
func signature(canonical, secret, region string, at time.Time) []byte {
	key := []byte("AWS4" + secret)
	for _, part := range []string{at.Format(dateFormat), region, service, terminator} {
		key = hmacSHA256(key, part)
	}

	return hmacSHA256(key, strings.Join([]string{
		algorithm, at.Format(timeFormat), scope(at, region), PayloadHash([]byte(canonical)),
	}, "\n"))
}

func hmacSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))

	return mac.Sum(nil)
}
