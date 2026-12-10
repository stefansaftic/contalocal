package s3

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// The published AWS example for a signed GET, so the canonical request and the
// key derivation are checked against something other than our own code.
func TestSignMatchesPublishedVector(t *testing.T) {
	req, err := http.NewRequest("GET", "http://examplebucket.s3.amazonaws.com/test.txt", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-9")
	req.Header.Set("x-amz-content-sha256", emptyPayload)
	req.Header.Set("x-amz-date", "20130524T000000Z")
	now, _ := time.Parse("20060102T150405Z", "20130524T000000Z")
	Sign(req, Config{
		AccessKey: "AKIAIOSFODNN7EXAMPLE",
		SecretKey: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
		Region:    "us-east-1",
	}, now)

	const want = "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41"
	got := req.Header.Get("Authorization")
	if !strings.HasSuffix(got, "Signature="+want) {
		t.Fatalf("signature mismatch:\n got %s", got)
	}
	if !strings.Contains(got, "Credential=AKIAIOSFODNN7EXAMPLE/20130524/us-east-1/s3/aws4_request") {
		t.Fatalf("credential scope: %s", got)
	}
	if !strings.Contains(got, "SignedHeaders=host;range;x-amz-content-sha256;x-amz-date") {
		t.Fatalf("signed headers: %s", got)
	}
}

func TestCanonicalQueryEncoding(t *testing.T) {
	got := canonicalQuery(map[string][]string{
		"continuation-token": {"a+b/c="},
		"list-type":          {"2"},
	})
	want := "continuation-token=a%2Bb%2Fc%3D&list-type=2"
	if got != want {
		t.Fatalf("canonical query = %q, want %q", got, want)
	}
}

func TestStats(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Errorf("unsigned request: %v", r.Header)
		}
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<ListAllMyBucketsResult><Buckets>
				<Bucket><Name>b1</Name></Bucket><Bucket><Name>b2</Name></Bucket>
			</Buckets></ListAllMyBucketsResult>`)
		case "/b1":
			pages++
			if pages == 1 {
				if got := r.URL.Query().Get("continuation-token"); got != "" {
					t.Errorf("first page token = %q", got)
				}
				fmt.Fprint(w, `<ListBucketResult>
					<IsTruncated>true</IsTruncated>
					<NextContinuationToken>tok+en/=</NextContinuationToken>
					<Contents><Key>a</Key><Size>10</Size></Contents>
				</ListBucketResult>`)
				return
			}
			if got := r.URL.Query().Get("continuation-token"); got != "tok+en/=" {
				t.Errorf("continuation token = %q", got)
			}
			fmt.Fprint(w, `<ListBucketResult>
				<IsTruncated>false</IsTruncated>
				<Contents><Key>b</Key><Size>5</Size></Contents>
			</ListBucketResult>`)
		case "/b2":
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	got, err := Stats(context.Background(), Config{
		Endpoint: srv.URL, AccessKey: "key", SecretKey: "secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Bytes != 15 || got.Objects != 2 {
		t.Fatalf("usage = %+v, want 15 bytes / 2 objects", got)
	}
	if pages != 2 {
		t.Fatalf("pages = %d", pages)
	}
}

func TestStatsErrors(t *testing.T) {
	if _, err := Stats(context.Background(), Config{Endpoint: "not a url"}); err == nil {
		t.Fatal("invalid endpoint accepted")
	}
	if _, err := Stats(context.Background(), Config{Endpoint: "http://127.0.0.1:1"}); err == nil {
		t.Fatal("missing credentials accepted")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<Error><Code>AccessDenied</Code></Error>", http.StatusForbidden)
	}))
	defer srv.Close()
	_, err := Stats(context.Background(), Config{Endpoint: srv.URL, AccessKey: "k", SecretKey: "s"})
	if err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("error = %v", err)
	}
}

func TestBucketsAndObjects(t *testing.T) {
	var listCalls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 ") {
			t.Errorf("unsigned request: %v", r.Header)
		}
		switch r.URL.Path {
		case "/":
			fmt.Fprint(w, `<ListAllMyBucketsResult><Buckets>
				<Bucket><Name>backups</Name><CreationDate>2026-01-02T03:04:05.000Z</CreationDate></Bucket>
			</Buckets></ListAllMyBucketsResult>`)
		case "/backups":
			listCalls++
			q := r.URL.Query()
			if q.Get("list-type") != "2" || q.Get("delimiter") != "/" || q.Get("max-keys") != "50" {
				t.Errorf("listing query: %v", q)
			}
			if q.Get("prefix") != "dir/" {
				t.Errorf("prefix = %q", q.Get("prefix"))
			}
			if listCalls == 1 {
				fmt.Fprint(w, `<ListBucketResult>
					<IsTruncated>true</IsTruncated>
					<NextContinuationToken>next+token/=</NextContinuationToken>
					<Contents><Key>dir/a.txt</Key><Size>12</Size><LastModified>2026-01-02T03:04:05.000Z</LastModified><ETag>&quot;abc&quot;</ETag></Contents>
					<CommonPrefixes><Prefix>dir/sub/</Prefix></CommonPrefixes>
				</ListBucketResult>`)
				return
			}
			if q.Get("continuation-token") != "next+token/=" {
				t.Errorf("token = %q", q.Get("continuation-token"))
			}
			fmt.Fprint(w, `<ListBucketResult><IsTruncated>false</IsTruncated>
				<Contents><Key>dir/b.txt</Key><Size>3</Size></Contents>
			</ListBucketResult>`)
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()

	cfg := Config{Endpoint: srv.URL, AccessKey: "key", SecretKey: "secret"}
	buckets, err := Buckets(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(buckets) != 1 || buckets[0].Name != "backups" || buckets[0].CreationDate == "" {
		t.Fatalf("buckets = %+v", buckets)
	}

	page, err := Objects(context.Background(), cfg, "backups", ListOptions{Prefix: "dir/", MaxKeys: 50})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Objects) != 1 || page.Objects[0].Key != "dir/a.txt" || page.Objects[0].Size != 12 {
		t.Fatalf("objects = %+v", page.Objects)
	}
	if page.Objects[0].ETag != "abc" {
		t.Fatalf("etag = %q", page.Objects[0].ETag)
	}
	if len(page.Prefixes) != 1 || page.Prefixes[0] != "dir/sub/" {
		t.Fatalf("prefixes = %v", page.Prefixes)
	}
	if page.NextToken == "" {
		t.Fatal("missing next token")
	}

	next, err := Objects(context.Background(), cfg, "backups",
		ListOptions{Prefix: "dir/", MaxKeys: 50, Token: page.NextToken})
	if err != nil {
		t.Fatal(err)
	}
	if len(next.Objects) != 1 || next.Objects[0].Key != "dir/b.txt" || next.NextToken != "" {
		t.Fatalf("next page = %+v", next)
	}
}

func TestGetObject(t *testing.T) {
	var rawPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPath = r.URL.EscapedPath()
		if r.URL.Path == "/backups/missing" {
			w.WriteHeader(404)
			fmt.Fprint(w, `<Error><Code>NoSuchKey</Code></Error>`)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "hello")
	}))
	defer srv.Close()

	cfg := Config{Endpoint: srv.URL, AccessKey: "key", SecretKey: "secret"}
	resp, err := GetObject(context.Background(), cfg, "backups", "a b+c.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello" || resp.Header.Get("Content-Type") != "text/plain" {
		t.Fatalf("object body/type = %q %q", body, resp.Header.Get("Content-Type"))
	}
	if want := "/backups/a%20b%2Bc.txt"; rawPath != want {
		t.Fatalf("raw path = %q, want %q", rawPath, want)
	}

	if _, err := GetObject(context.Background(), cfg, "backups", "missing"); err == nil ||
		!strings.Contains(err.Error(), "NoSuchKey") {
		t.Fatalf("missing object error = %v", err)
	}
}

func TestURIPathEncoding(t *testing.T) {
	if got := uriEncodePath("/b/a b+c/ü"); got != "/b/a%20b%2Bc/%C3%BC" {
		t.Fatalf("encoded path = %q", got)
	}
}

func TestObjectMutations(t *testing.T) {
	type call struct{ method, path, contentType, payload string }
	var calls []call
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		calls = append(calls, call{
			method: r.Method, path: r.URL.Path,
			contentType: r.Header.Get("Content-Type"),
			payload:     r.Header.Get("x-amz-content-sha256"),
		})
		if r.Method == "PUT" && r.URL.Path == "/newbucket/dir/a.txt" {
			sum := sha256.Sum256(body)
			if hex.EncodeToString(sum[:]) != r.Header.Get("x-amz-content-sha256") {
				t.Errorf("payload hash does not match the body")
			}
			if string(body) != "hello" {
				t.Errorf("body = %q", body)
			}
		}
		if r.URL.Path == "/denied" {
			w.WriteHeader(403)
			fmt.Fprint(w, `<Error><Code>AccessDenied</Code></Error>`)
			return
		}
		w.WriteHeader(204)
	}))
	defer srv.Close()

	cfg := Config{Endpoint: srv.URL, AccessKey: "key", SecretKey: "secret"}
	ctx := context.Background()
	if err := CreateBucket(ctx, cfg, "newbucket"); err != nil {
		t.Fatal(err)
	}
	if err := PutObject(ctx, cfg, "newbucket", "dir/a.txt", "text/plain", []byte("hello")); err != nil {
		t.Fatal(err)
	}
	if err := DeleteObject(ctx, cfg, "newbucket", "dir/a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := DeleteBucket(ctx, cfg, "newbucket"); err != nil {
		t.Fatal(err)
	}

	want := []call{
		{method: "PUT", path: "/newbucket", payload: emptyPayload},
		{method: "PUT", path: "/newbucket/dir/a.txt", contentType: "text/plain", payload: "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"},
		{method: "DELETE", path: "/newbucket/dir/a.txt", payload: emptyPayload},
		{method: "DELETE", path: "/newbucket", payload: emptyPayload},
	}
	if len(calls) != len(want) {
		t.Fatalf("calls = %+v", calls)
	}
	for i := range want {
		if calls[i].method != want[i].method || calls[i].path != want[i].path ||
			calls[i].payload != want[i].payload {
			t.Fatalf("call %d = %+v, want %+v", i, calls[i], want[i])
		}
		if want[i].contentType != "" && calls[i].contentType != want[i].contentType {
			t.Fatalf("call %d content type = %q", i, calls[i].contentType)
		}
	}

	if err := DeleteBucket(ctx, cfg, "denied"); err == nil ||
		!strings.Contains(err.Error(), "AccessDenied") {
		t.Fatalf("denied delete error = %v", err)
	}
}
