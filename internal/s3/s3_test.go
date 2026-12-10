package s3

import (
	"context"
	"fmt"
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
