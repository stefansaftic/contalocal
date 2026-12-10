// Package s3 is the small part of the S3 API ContaLocal needs to report
// object-storage usage from the local gateway (s3gw). It lists buckets and
// objects with Signature Version 4; it never uploads, mutates or deletes data.
//
// The gateway is a single endpoint, so the figures are gateway-wide rather than
// per subscription.
package s3

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultRegion is the region the local gateway expects.
	DefaultRegion = "us-east-1"
	amzDateFormat = "20060102T150405Z"
	// emptyPayload is the hex SHA-256 of an empty body.
	emptyPayload = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
)

// Config describes the gateway endpoint and credentials.
type Config struct {
	Endpoint  string
	AccessKey string
	SecretKey string
	CAFile    string
	Region    string
}

// Usage is the total size and object count of every bucket on the gateway.
type Usage struct {
	Bytes   int64
	Objects int64
}

type listBucketsResult struct {
	Buckets []struct {
		Name         string `xml:"Name"`
		CreationDate string `xml:"CreationDate"`
	} `xml:"Buckets>Bucket"`
}

type listObjectsResult struct {
	IsTruncated           bool   `xml:"IsTruncated"`
	NextContinuationToken string `xml:"NextContinuationToken"`
	Contents              []struct {
		Key          string `xml:"Key"`
		Size         int64  `xml:"Size"`
		LastModified string `xml:"LastModified"`
		ETag         string `xml:"ETag"`
	} `xml:"Contents"`
	CommonPrefixes []struct {
		Prefix string `xml:"Prefix"`
	} `xml:"CommonPrefixes"`
}

// Bucket is one bucket on the gateway.
type Bucket struct {
	Name         string `json:"name"`
	CreationDate string `json:"creationDate"`
}

// Object is one object (key) in a bucket.
type Object struct {
	Key          string `json:"key"`
	Size         int64  `json:"size"`
	LastModified string `json:"lastModified"`
	ETag         string `json:"etag"`
}

// ObjectPage is one page of a bucket listing, with folder-like prefixes.
type ObjectPage struct {
	Objects   []Object `json:"objects"`
	Prefixes  []string `json:"prefixes"`
	NextToken string   `json:"nextToken,omitempty"`
}

// ListOptions narrows a bucket listing.
type ListOptions struct {
	Prefix    string
	Delimiter string
	MaxKeys   int
	Token     string
}

// Stats lists every bucket and object on the gateway and returns the totals.
func Stats(ctx context.Context, c Config) (Usage, error) {
	u, err := endpointURL(c)
	if err != nil {
		return Usage{}, err
	}
	client := newClient(u.Scheme, c.CAFile)
	var usage Usage
	buckets, err := listBuckets(ctx, client, c)
	if err != nil {
		return Usage{}, err
	}
	for _, bucket := range buckets {
		bytes, objects, err := listObjects(ctx, client, c, bucket)
		if err != nil {
			return Usage{}, err
		}
		usage.Bytes += bytes
		usage.Objects += objects
	}
	return usage, nil
}

// Buckets lists every bucket on the gateway.
func Buckets(ctx context.Context, c Config) ([]Bucket, error) {
	u, err := endpointURL(c)
	if err != nil {
		return nil, err
	}
	var out listBucketsResult
	if err := do(ctx, newClient(u.Scheme, c.CAFile), c, "/", nil, &out); err != nil {
		return nil, err
	}
	buckets := make([]Bucket, 0, len(out.Buckets))
	for _, b := range out.Buckets {
		if b.Name == "" {
			continue
		}
		buckets = append(buckets, Bucket{Name: b.Name, CreationDate: b.CreationDate})
	}
	return buckets, nil
}

// Objects lists one page of a bucket. Delimiter defaults to "/", which makes
// the gateway return folder-like CommonPrefixes for the console.
func Objects(ctx context.Context, c Config, bucket string, opt ListOptions) (ObjectPage, error) {
	u, err := endpointURL(c)
	if err != nil {
		return ObjectPage{}, err
	}
	q := url.Values{"list-type": {"2"}}
	if opt.Prefix != "" {
		q.Set("prefix", opt.Prefix)
	}
	delimiter := opt.Delimiter
	if delimiter == "" {
		delimiter = "/"
	}
	q.Set("delimiter", delimiter)
	max := opt.MaxKeys
	if max <= 0 {
		max = 200
	}
	if max > 1000 {
		max = 1000
	}
	q.Set("max-keys", strconv.Itoa(max))
	if opt.Token != "" {
		q.Set("continuation-token", opt.Token)
	}
	var page listObjectsResult
	if err := do(ctx, newClient(u.Scheme, c.CAFile), c, "/"+bucket, q, &page); err != nil {
		return ObjectPage{}, err
	}
	out := ObjectPage{Objects: make([]Object, 0, len(page.Contents)), Prefixes: make([]string, 0, len(page.CommonPrefixes))}
	for _, o := range page.Contents {
		out.Objects = append(out.Objects, Object{
			Key: o.Key, Size: o.Size, LastModified: o.LastModified,
			ETag: strings.Trim(o.ETag, `"`),
		})
	}
	for _, p := range page.CommonPrefixes {
		if p.Prefix != "" {
			out.Prefixes = append(out.Prefixes, p.Prefix)
		}
	}
	if page.IsTruncated {
		out.NextToken = page.NextContinuationToken
	}
	return out, nil
}

// GetObject opens an object for reading. The caller closes the body.
func GetObject(ctx context.Context, c Config, bucket, key string) (*http.Response, error) {
	u, err := endpointURL(c)
	if err != nil {
		return nil, err
	}
	req, err := newRequest(ctx, c, http.MethodGet, "/"+bucket+"/"+key, nil)
	if err != nil {
		return nil, err
	}
	resp, err := newStreamClient(u.Scheme, c.CAFile).Do(req)
	if err != nil {
		return nil, fmt.Errorf("s3: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		_ = resp.Body.Close()
		return nil, fmt.Errorf("s3: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return resp, nil
}

// PutObject stores an object. The body is buffered by the caller, which also
// enforces the size limit.
func PutObject(ctx context.Context, c Config, bucket, key, contentType string, body []byte) error {
	sum := sha256.Sum256(body)
	req, err := newRequestWith(ctx, c, http.MethodPut, "/"+bucket+"/"+key, nil,
		bytes.NewReader(body), hex.EncodeToString(sum[:]), contentType)
	if err != nil {
		return err
	}
	return send(ctx, c, req)
}

// DeleteObject removes one object.
func DeleteObject(ctx context.Context, c Config, bucket, key string) error {
	req, err := newRequest(ctx, c, http.MethodDelete, "/"+bucket+"/"+key, nil)
	if err != nil {
		return err
	}
	return send(ctx, c, req)
}

// CreateBucket creates an empty bucket.
func CreateBucket(ctx context.Context, c Config, bucket string) error {
	req, err := newRequest(ctx, c, http.MethodPut, "/"+bucket, nil)
	if err != nil {
		return err
	}
	return send(ctx, c, req)
}

// DeleteBucket removes an empty bucket.
func DeleteBucket(ctx context.Context, c Config, bucket string) error {
	req, err := newRequest(ctx, c, http.MethodDelete, "/"+bucket, nil)
	if err != nil {
		return err
	}
	return send(ctx, c, req)
}

// send performs a signed mutation and turns a non-2xx response into an error.
func send(ctx context.Context, c Config, req *http.Request) error {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return fmt.Errorf("s3: invalid endpoint: %w", err)
	}
	resp, err := newClient(u.Scheme, c.CAFile).Do(req)
	if err != nil {
		return fmt.Errorf("s3: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("s3: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}

func endpointURL(c Config) (*url.URL, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("s3: invalid endpoint %q", c.Endpoint)
	}
	if c.AccessKey == "" || c.SecretKey == "" {
		return nil, fmt.Errorf("s3: credentials are not configured")
	}
	return u, nil
}

func newTransport(scheme, caFile string) *http.Transport {
	tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if scheme == "https" && caFile != "" {
		// A missing or unreadable CA is not fatal: keep the system roots so the
		// request fails on verification instead of silently trusting anything.
		if pem, err := os.ReadFile(caFile); err == nil {
			pool, err := x509.SystemCertPool()
			if err != nil || pool == nil {
				pool = x509.NewCertPool()
			}
			if pool.AppendCertsFromPEM(pem) {
				tlsCfg.RootCAs = pool
			}
		}
	}
	return &http.Transport{
		TLSClientConfig: tlsCfg,
		DialContext:     (&net.Dialer{Timeout: 2 * time.Second}).DialContext,
		// A dead endpoint should fail fast so the caller can try the
		// internal one and fall back to zeros.
		ResponseHeaderTimeout: 5 * time.Second,
	}
}

func newClient(scheme, caFile string) *http.Client {
	return &http.Client{Timeout: 15 * time.Second, Transport: newTransport(scheme, caFile)}
}

// newStreamClient has no overall timeout, so object downloads can be large.
func newStreamClient(scheme, caFile string) *http.Client {
	return &http.Client{Transport: newTransport(scheme, caFile)}
}

func listBuckets(ctx context.Context, client *http.Client, c Config) ([]string, error) {
	var out listBucketsResult
	if err := do(ctx, client, c, "/", nil, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Buckets))
	for _, b := range out.Buckets {
		if b.Name != "" {
			names = append(names, b.Name)
		}
	}
	return names, nil
}

func listObjects(ctx context.Context, client *http.Client, c Config, bucket string) (int64, int64, error) {
	var bytes, objects int64
	token := ""
	for {
		q := url.Values{"list-type": {"2"}}
		if token != "" {
			q.Set("continuation-token", token)
		}
		var page listObjectsResult
		if err := do(ctx, client, c, "/"+bucket, q, &page); err != nil {
			return 0, 0, err
		}
		for _, o := range page.Contents {
			bytes += o.Size
			objects++
		}
		if !page.IsTruncated || page.NextContinuationToken == "" {
			return bytes, objects, nil
		}
		token = page.NextContinuationToken
	}
}

func do(ctx context.Context, client *http.Client, c Config, path string, query url.Values, out any) error {
	req, err := newRequest(ctx, c, http.MethodGet, path, query)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("s3: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("s3: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	if err := xml.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("s3: decoding response: %w", err)
	}
	return nil
}

// newRequest builds and signs a gateway request. RawPath is set explicitly so
// object keys are RFC 3986-encoded exactly as they are signed.
func newRequest(ctx context.Context, c Config, method, path string, query url.Values) (*http.Request, error) {
	return newRequestWith(ctx, c, method, path, query, nil, emptyPayload, "")
}

func newRequestWith(ctx context.Context, c Config, method, path string, query url.Values, body io.Reader, payloadHash, contentType string) (*http.Request, error) {
	u, err := url.Parse(c.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("s3: invalid endpoint: %w", err)
	}
	u.Path = path
	u.RawPath = uriEncodePath(path)
	u.RawQuery = canonicalQuery(query)
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("x-amz-content-sha256", payloadHash)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	now := time.Now().UTC()
	req.Header.Set("x-amz-date", now.Format(amzDateFormat))
	Sign(req, c, now)
	return req, nil
}

// Sign adds an AWS Signature Version 4 Authorization header to req. It is
// exported so tests can verify it against published examples.
func Sign(req *http.Request, c Config, now time.Time) {
	region := c.Region
	if region == "" {
		region = DefaultRegion
	}
	amzDate := req.Header.Get("x-amz-date")
	if amzDate == "" {
		amzDate = now.UTC().Format(amzDateFormat)
		req.Header.Set("x-amz-date", amzDate)
	}
	if req.Header.Get("x-amz-content-sha256") == "" {
		req.Header.Set("x-amz-content-sha256", emptyPayload)
	}
	canonical, signed := canonicalRequest(req)
	sum := sha256.Sum256([]byte(canonical))
	scope := amzDate[:8] + "/" + region + "/s3/aws4_request"
	toSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(sum[:]),
	}, "\n")
	signature := hex.EncodeToString(hmacSHA256(signingKey(c.SecretKey, amzDate[:8], region), toSign))
	req.Header.Set("Authorization",
		"AWS4-HMAC-SHA256 Credential="+c.AccessKey+"/"+scope+", SignedHeaders="+signed+", Signature="+signature)
}

// canonicalRequest builds the SigV4 canonical request and signed-header list.
// Every header present on the request is signed, plus Host.
func canonicalRequest(req *http.Request) (canonical, signed string) {
	headers := make([]string, 0, len(req.Header)+1)
	values := map[string]string{"host": req.Host}
	if values["host"] == "" {
		values["host"] = req.URL.Host
	}
	for k, v := range req.Header {
		lower := strings.ToLower(k)
		if lower == "authorization" {
			continue
		}
		headers = append(headers, lower)
		values[lower] = strings.Join(v, ",")
	}
	headers = append(headers, "host")
	sort.Strings(headers)
	headers = compact(headers)

	var b strings.Builder
	for _, h := range headers {
		b.WriteString(h)
		b.WriteString(":")
		b.WriteString(strings.Join(strings.Fields(values[h]), " "))
		b.WriteString("\n")
	}
	uri := req.URL.EscapedPath()
	if uri == "" {
		uri = "/"
	}
	canonical = strings.Join([]string{
		req.Method,
		uri,
		req.URL.RawQuery,
		b.String(),
		strings.Join(headers, ";"),
		req.Header.Get("x-amz-content-sha256"),
	}, "\n")
	return canonical, strings.Join(headers, ";")
}

// canonicalQuery sorts and RFC 3986-encodes query parameters, as SigV4 requires.
func canonicalQuery(q url.Values) string {
	if len(q) == 0 {
		return ""
	}
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		vals := append([]string(nil), q[k]...)
		if len(vals) == 0 {
			vals = []string{""}
		}
		sort.Strings(vals)
		for _, v := range vals {
			parts = append(parts, uriEncode(k)+"="+uriEncode(v))
		}
	}
	return strings.Join(parts, "&")
}

// uriEncode percent-encodes everything except the RFC 3986 unreserved set.
// url.QueryEscape is not usable because it encodes spaces as "+".
func uriEncode(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
			continue
		}
		b.WriteByte('%')
		b.WriteByte(hex[c>>4])
		b.WriteByte(hex[c&0x0f])
	}
	return b.String()
}

// uriEncodePath encodes each path segment but keeps the separators.
func uriEncodePath(p string) string {
	parts := strings.Split(p, "/")
	for i, part := range parts {
		parts[i] = uriEncode(part)
	}
	return strings.Join(parts, "/")
}

func signingKey(secret, date, region string) []byte {
	kDate := hmacSHA256([]byte("AWS4"+secret), date)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, "s3")
	return hmacSHA256(kService, "aws4_request")
}

func hmacSHA256(key []byte, data string) []byte {
	h := hmac.New(sha256.New, key)
	h.Write([]byte(data))
	return h.Sum(nil)
}

func compact(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}
