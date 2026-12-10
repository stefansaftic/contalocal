// Package objectstorage implements the ContaLocal Object Storage management API
// (/v1/object-storages). This is the ordering/metadata API, not the S3 API
// itself: the actual buckets and objects live in a local S3 gateway (s3gw,
// which is Ceph RGW, the same engine family ContaLocal uses).
package objectstorage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"mime"
	"net/http"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/s3"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	// Coll is the store collection holding object storage subscriptions.
	Coll = "object-storages"

	dateTimeFmt = "2006-01-02T15:04:05.000Z"
	dateFmt     = "2006-01-02"
)

// regions are the regions the real Object Storage API offers. The response's
// dataCenter is the region code in the published examples.
var regions = map[string]string{
	"EU":         "European Union",
	"US-central": "United States (Central)",
	"SIN":        "Asia (Singapore)",
}

// fallbackS3URL is used when CONTA_LOCAL_S3_URL is empty.
var fallbackS3URL = map[string]string{
	"EU":         "https://eu2.s3.contalocal.internal",
	"US-central": "https://usc1.s3.contalocal.internal",
	"SIN":        "https://sin1.s3.contalocal.internal",
}

type Service struct {
	d server.Deps

	mu        sync.Mutex
	usageAt   time.Time
	lastUsage s3.Usage
}

// usageTTL bounds how often the gateway is listed while the console polls.
const usageTTL = 30 * time.Second

func New() *Service { return &Service{} }

func (*Service) Name() string { return "object-storages" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.HandleOpen("GET", "/_contalocal/object-storage", s.connection)
	r.HandleOpen("GET", "/_contalocal/s3/buckets", s.s3Buckets)
	r.HandleOpen("PUT", "/_contalocal/s3/buckets/{bucket}", s.s3CreateBucket)
	r.HandleOpen("DELETE", "/_contalocal/s3/buckets/{bucket}", s.s3DeleteBucket)
	r.HandleOpen("GET", "/_contalocal/s3/buckets/{bucket}/objects", s.s3Objects)
	r.HandleOpen("GET", "/_contalocal/s3/buckets/{bucket}/object", s.s3Object)
	r.HandleOpen("PUT", "/_contalocal/s3/buckets/{bucket}/object", s.s3PutObject)
	r.HandleOpen("DELETE", "/_contalocal/s3/buckets/{bucket}/object", s.s3DeleteObject)
	r.Handle("GET", "/v1/object-storages", s.list)
	r.Handle("POST", "/v1/object-storages", s.create)
	r.Handle("GET", "/v1/object-storages/{objectStorageId}", s.get)
	r.Handle("PATCH", "/v1/object-storages/{objectStorageId}", s.update)
	r.Handle("POST", "/v1/object-storages/{objectStorageId}/resize", s.resize)
	r.Handle("GET", "/v1/object-storages/{objectStorageId}/stats", s.stats)
	r.Handle("PATCH", "/v1/object-storages/{objectStorageId}/cancel", s.cancel)
	r.Handle("GET", "/v1/users/{userId}/object-storages/credentials", s.listCredentials)
	r.Handle("GET", "/v1/users/{userId}/object-storages/{objectStorageId}/credentials/{credentialId}", s.getCredential)
	r.Handle("PATCH", "/v1/users/{userId}/object-storages/{objectStorageId}/credentials/{credentialId}", s.rotateCredential)
}

type autoScalingBody struct {
	State        *string  `json:"state"`
	SizeLimitTB  *float64 `json:"sizeLimitTB"`
	ErrorMessage *string  `json:"errorMessage"`
}

type createBody struct {
	Region                *string          `json:"region"`
	TotalPurchasedSpaceTB *float64         `json:"totalPurchasedSpaceTB"`
	DisplayName           *string          `json:"displayName"`
	AutoScaling           *autoScalingBody `json:"autoScaling"`
}

func (s *Service) list(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	var kept []map[string]any
	for _, d := range docs {
		if v := q.Get("dataCenterName"); v != "" &&
			!contains(d["dataCenter"], v) && !contains(d["region"], v) {
			continue
		}
		if v := q.Get("s3TenantId"); v != "" && str(d["s3TenantId"]) != v {
			continue
		}
		if v := q.Get("region"); v != "" &&
			!strings.EqualFold(str(d["_regionCode"]), v) && !strings.EqualFold(str(d["region"]), v) {
			continue
		}
		if v := q.Get("displayName"); v != "" && !contains(d["displayName"], v) {
			continue
		}
		kept = append(kept, s.view(r.Context(), d))
	}
	httpx.List(w, r, kept)
}

func (s *Service) create(w http.ResponseWriter, r *http.Request) {
	var b createBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	regionInput := "EU"
	if b.Region != nil && strings.TrimSpace(*b.Region) != "" {
		regionInput = *b.Region
	}
	code, regionName, ok := lookupRegion(regionInput)
	if !ok {
		httpx.ErrorMessages(w, 400, []string{"region must be one of: EU, US-central, SIN"})
		return
	}
	space := 0.25
	if b.TotalPurchasedSpaceTB != nil {
		space = *b.TotalPurchasedSpaceTB
	}
	if space <= 0 {
		httpx.ErrorMessages(w, 400, []string{"totalPurchasedSpaceTB must be greater than 0"})
		return
	}
	as, err := buildAutoScaling(b.AutoScaling)
	if err != nil {
		httpx.ErrorMessages(w, 400, []string{err.Error()})
		return
	}
	if s.existsInRegion(code) {
		httpx.Error(w, 409, "An object storage already exists in region "+code)
		return
	}
	name := ""
	if b.DisplayName != nil {
		name = strings.TrimSpace(*b.DisplayName)
	}
	if name != "" {
		if m := validDisplayName(name); m != "" {
			httpx.ErrorMessages(w, 400, []string{m})
			return
		}
		if s.nameTaken(name, "") {
			httpx.Error(w, 409, "displayName "+name+" is already in use")
			return
		}
	} else {
		name = s.generatedName()
	}
	id := newUUID()
	credID, err := s.d.Store.NextID("object-storage-credentials")
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"objectStorageId":       id,
		"createdDate":           s.d.Now().UTC().Format(dateTimeFmt),
		"cancelDate":            nil,
		"autoScaling":           as,
		"dataCenter":            code,
		"totalPurchasedSpaceTB": space,
		"s3Url":                 s.s3URL(code),
		"s3TenantId":            s.s3TenantID(),
		"status":                "READY",
		"region":                regionName,
		"displayName":           name,
		"_regionCode":           code,
		"_credentialId":         credID,
	}
	if err := s.d.Store.Put(Coll, id, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, s.view(r.Context(), doc), "/v1/object-storages/"+id)
}

func (s *Service) get(w http.ResponseWriter, r *http.Request) {
	_, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, s.view(r.Context(), doc), "/v1/object-storages/"+str(doc["objectStorageId"]))
}

func (s *Service) update(w http.ResponseWriter, r *http.Request) {
	_, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		DisplayName *string `json:"displayName"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.DisplayName == nil || strings.TrimSpace(*b.DisplayName) == "" {
		httpx.ErrorMessages(w, 400, []string{"displayName should not be empty"})
		return
	}
	name := strings.TrimSpace(*b.DisplayName)
	if m := validDisplayName(name); m != "" {
		httpx.ErrorMessages(w, 400, []string{m})
		return
	}
	if s.nameTaken(name, str(doc["objectStorageId"])) {
		httpx.Error(w, 409, "displayName "+name+" is already in use")
		return
	}
	doc["displayName"] = name
	if err := s.d.Store.Put(Coll, str(doc["objectStorageId"]), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, s.view(r.Context(), doc), "/v1/object-storages/"+str(doc["objectStorageId"]))
}

func (s *Service) resize(w http.ResponseWriter, r *http.Request) {
	_, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		TotalPurchasedSpaceTB *float64         `json:"totalPurchasedSpaceTB"`
		AutoScaling           *autoScalingBody `json:"autoScaling"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.TotalPurchasedSpaceTB != nil {
		newSpace := *b.TotalPurchasedSpaceTB
		if newSpace < asFloat(doc["totalPurchasedSpaceTB"]) {
			httpx.ErrorMessages(w, 400, []string{"totalPurchasedSpaceTB cannot be decreased"})
			return
		}
		doc["totalPurchasedSpaceTB"] = newSpace
	}
	if b.AutoScaling != nil {
		as, err := buildAutoScaling(b.AutoScaling)
		if err != nil {
			httpx.ErrorMessages(w, 400, []string{err.Error()})
			return
		}
		doc["autoScaling"] = as
	}
	if err := s.d.Store.Put(Coll, str(doc["objectStorageId"]), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, s.view(r.Context(), doc), "/v1/object-storages/"+str(doc["objectStorageId"]))
}

func (s *Service) stats(w http.ResponseWriter, r *http.Request) {
	_, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	id := str(doc["objectStorageId"])
	usage := s.usageCached(r.Context(), doc)
	usedTB, percent := s.usageNumbers(doc, usage)
	httpx.Single(w, 200, map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"usedSpaceTB":         usedTB,
		"usedSpacePercentage": percent,
		"numberOfObjects":     usage.Objects,
	}, "/v1/object-storages/stats/"+id)
}

// view renders an object storage with the usage fields the schema requires.
func (s *Service) view(ctx context.Context, doc store.Doc) map[string]any {
	out := httpx.Public(doc)
	usedTB, percent := s.usageNumbers(doc, s.usageCached(ctx, doc))
	out["usedSpaceTB"] = usedTB
	out["usedSpacePercentage"] = percent
	return out
}

func (s *Service) usageNumbers(doc store.Doc, usage s3.Usage) (tb float64, percent float64) {
	tb = round(float64(usage.Bytes)/1e12, 6)
	if purchased := asFloat(doc["totalPurchasedSpaceTB"]); purchased > 0 {
		percent = round(tb/purchased*100, 2)
	}
	return tb, percent
}

// invalidateUsage drops the cached totals after a write through the console,
// so a fresh upload is reflected by the next list/stats request.
func (s *Service) invalidateUsage() {
	s.mu.Lock()
	s.usageAt = time.Time{}
	s.mu.Unlock()
}

// usageCached reads the gateway at most once per TTL. A failed read is cached
// too (as zero usage) so a stopped gateway does not slow every request.
func (s *Service) usageCached(ctx context.Context, doc store.Doc) s3.Usage {
	s.mu.Lock()
	if !s.usageAt.IsZero() && time.Since(s.usageAt) < usageTTL {
		usage := s.lastUsage
		s.mu.Unlock()
		return usage
	}
	s.mu.Unlock()

	usage, err := s.usage(ctx, doc)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.usageAt = time.Now()
	if err != nil {
		// The gateway is optional; report zeros rather than failing the whole
		// metadata API when it is not running.
		log.Printf("object-storage: reading usage from the gateway: %v", err)
		s.lastUsage = s3.Usage{}
		return s.lastUsage
	}
	s.lastUsage = usage
	return usage
}

// usage reads the gateway's totals, trying the public endpoint first and the
// internal one second.
func (s *Service) usage(ctx context.Context, doc store.Doc) (s3.Usage, error) {
	var last error
	for _, endpoint := range s.s3Endpoints() {
		usage, err := s3.Stats(ctx, s.s3Config(endpoint))
		if err == nil {
			return usage, nil
		}
		last = err
	}
	return s3.Usage{}, last
}

// s3Endpoints returns the gateway endpoints to try, in order. The internal one
// is skipped when it duplicates the public one or is empty.
func (s *Service) s3Endpoints() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, endpoint := range []string{s.s3URL("EU"), s.d.Cfg.S3InternalURL} {
		if endpoint == "" || seen[endpoint] {
			continue
		}
		seen[endpoint] = true
		out = append(out, endpoint)
	}
	return out
}

func (s *Service) s3Config(endpoint string) s3.Config {
	return s3.Config{
		Endpoint:  endpoint,
		AccessKey: s.d.Cfg.S3AccessKey,
		SecretKey: s.d.Cfg.S3SecretKey,
		CAFile:    s.d.Cfg.S3CACert,
	}
}

// ---- bucket browser (emulator-only admin API) ----

var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

func validBucket(name string) bool {
	return bucketNameRe.MatchString(name) && !strings.Contains(name, "..")
}

func (s *Service) s3Buckets(w http.ResponseWriter, r *http.Request) {
	var last error
	for _, endpoint := range s.s3Endpoints() {
		buckets, err := s3.Buckets(r.Context(), s.s3Config(endpoint))
		if err == nil {
			httpx.JSON(w, 200, map[string]any{"buckets": buckets})
			return
		}
		last = err
	}
	s3Fail(w, last)
}

func (s *Service) s3Objects(w http.ResponseWriter, r *http.Request) {
	bucket := r.PathValue("bucket")
	if !validBucket(bucket) {
		httpx.Error(w, 400, "invalid bucket name")
		return
	}
	q := r.URL.Query()
	max, _ := strconv.Atoi(q.Get("max-keys"))
	opts := s3.ListOptions{
		Prefix:  q.Get("prefix"),
		MaxKeys: max,
		Token:   q.Get("continuation-token"),
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		page, err := s3.Objects(r.Context(), s.s3Config(endpoint), bucket, opts)
		if err == nil {
			httpx.JSON(w, 200, page)
			return
		}
		last = err
	}
	if last != nil && strings.Contains(last.Error(), "NoSuchBucket") {
		httpx.Error(w, 404, "bucket "+bucket+" not found")
		return
	}
	s3Fail(w, last)
}

func (s *Service) s3Object(w http.ResponseWriter, r *http.Request) {
	bucket := r.PathValue("bucket")
	key := r.URL.Query().Get("key")
	if !validBucket(bucket) {
		httpx.Error(w, 400, "invalid bucket name")
		return
	}
	if key == "" {
		httpx.Error(w, 400, "key is required")
		return
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		resp, err := s3.GetObject(r.Context(), s.s3Config(endpoint), bucket, key)
		if err != nil {
			last = err
			continue
		}
		defer resp.Body.Close()
		name := path.Base(key)
		if name == "." || name == "/" {
			name = "object"
		}
		w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		if l := resp.Header.Get("Content-Length"); l != "" {
			w.Header().Set("Content-Length", l)
		}
		if lm := resp.Header.Get("Last-Modified"); lm != "" {
			w.Header().Set("Last-Modified", lm)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, resp.Body)
		return
	}
	if last != nil && strings.Contains(last.Error(), "NoSuchKey") {
		httpx.Error(w, 404, "object "+key+" not found")
		return
	}
	s3Fail(w, last)
}

func s3Fail(w http.ResponseWriter, err error) {
	msg := "S3 gateway unreachable"
	if err != nil {
		msg += ": " + err.Error()
	}
	httpx.Error(w, 502, msg)
}

// maxUpload limits console uploads; the gateway itself has no such limit.
const maxUpload = 64 << 20

func (s *Service) s3CreateBucket(w http.ResponseWriter, r *http.Request) {
	bucket := r.PathValue("bucket")
	if !validBucket(bucket) {
		httpx.Error(w, 400, "invalid bucket name")
		return
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		if err := s3.CreateBucket(r.Context(), s.s3Config(endpoint), bucket); err == nil {
			s.invalidateUsage()
			httpx.NoContent(w)
			return
		} else {
			last = err
		}
	}
	s3WriteError(w, last)
}

func (s *Service) s3DeleteBucket(w http.ResponseWriter, r *http.Request) {
	bucket := r.PathValue("bucket")
	if !validBucket(bucket) {
		httpx.Error(w, 400, "invalid bucket name")
		return
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		if err := s3.DeleteBucket(r.Context(), s.s3Config(endpoint), bucket); err == nil {
			s.invalidateUsage()
			httpx.NoContent(w)
			return
		} else {
			last = err
		}
	}
	s3WriteError(w, last)
}

func (s *Service) s3PutObject(w http.ResponseWriter, r *http.Request) {
	bucket, key, ok := s.objectTarget(w, r)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxUpload+1))
	if err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if len(body) > maxUpload {
		httpx.Error(w, 413, "uploads through the console are limited to 64 MB; use aws s3 or rclone for larger objects")
		return
	}
	contentType := r.Header.Get("Content-Type")
	if contentType == "" {
		if len(body) == 0 {
			contentType = "application/octet-stream"
		} else {
			contentType = http.DetectContentType(body)
		}
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		if err := s3.PutObject(r.Context(), s.s3Config(endpoint), bucket, key, contentType, body); err == nil {
			s.invalidateUsage()
			httpx.NoContent(w)
			return
		} else {
			last = err
		}
	}
	s3WriteError(w, last)
}

func (s *Service) s3DeleteObject(w http.ResponseWriter, r *http.Request) {
	bucket, key, ok := s.objectTarget(w, r)
	if !ok {
		return
	}
	var last error
	for _, endpoint := range s.s3Endpoints() {
		if err := s3.DeleteObject(r.Context(), s.s3Config(endpoint), bucket, key); err == nil {
			s.invalidateUsage()
			httpx.NoContent(w)
			return
		} else {
			last = err
		}
	}
	s3WriteError(w, last)
}

func (s *Service) objectTarget(w http.ResponseWriter, r *http.Request) (bucket, key string, ok bool) {
	bucket = r.PathValue("bucket")
	key = r.URL.Query().Get("key")
	if !validBucket(bucket) {
		httpx.Error(w, 400, "invalid bucket name")
		return "", "", false
	}
	if key == "" {
		httpx.Error(w, 400, "key is required")
		return "", "", false
	}
	return bucket, key, true
}

func s3WriteError(w http.ResponseWriter, err error) {
	if err == nil {
		s3Fail(w, err)
		return
	}
	msg := err.Error()
	for _, c := range []struct {
		needle string
		status int
		text   string
	}{
		{"BucketAlreadyExists", http.StatusConflict, "bucket already exists"},
		{"BucketAlreadyOwnedByYou", http.StatusConflict, "bucket already exists"},
		{"BucketNotEmpty", http.StatusConflict, "bucket is not empty"},
		{"NoSuchBucket", http.StatusNotFound, "bucket not found"},
		{"NoSuchKey", http.StatusNotFound, "object not found"},
	} {
		if strings.Contains(msg, c.needle) {
			httpx.Error(w, c.status, c.text)
			return
		}
	}
	s3Fail(w, err)
}

// round keeps API numbers readable while staying deterministic.
func round(v float64, decimals int) float64 {
	p := math.Pow(10, float64(decimals))
	return math.Round(v*p) / p
}

func (s *Service) cancel(w http.ResponseWriter, r *http.Request) {
	_, doc, ok := s.find(w, r)
	if !ok {
		return
	}
	var b struct {
		CancelDate *string `json:"cancelDate"`
	}
	if err := decodeOptional(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	date := s.d.Now().UTC()
	if b.CancelDate != nil && strings.TrimSpace(*b.CancelDate) != "" {
		parsed, err := parseDate(strings.TrimSpace(*b.CancelDate))
		if err != nil {
			httpx.ErrorMessages(w, 400, []string{"cancelDate must be a date (YYYY-MM-DD)"})
			return
		}
		date = parsed
	}
	doc["cancelDate"] = date.Format(dateFmt)
	if err := s.d.Store.Put(Coll, str(doc["objectStorageId"]), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, s.view(r.Context(), doc), "/v1/object-storages/"+str(doc["objectStorageId"]))
}

// connection exposes the local S3 endpoint and credentials. This is an
// emulator-only admin endpoint, not part of the emulated API.
func (s *Service) connection(w http.ResponseWriter, r *http.Request) {
	httpx.JSON(w, 200, map[string]any{
		"endpoint":         s.d.Cfg.S3URL,
		"internalEndpoint": s.d.Cfg.S3InternalURL,
		"accessKey":        s.d.Cfg.S3AccessKey,
		"secretKey":        s.d.Cfg.S3SecretKey,
		"region":           "us-east-1",
		"s3TenantId":       s.s3TenantID(),
		"backend":          "s3gw (Ceph RGW)",
	})
}

// credential renders the S3 credential record for an object storage. The real
// API keeps credentials per user/object storage; the local gateway has a
// single fixed key pair, so every object storage reports the same values.
func (s *Service) credential(doc store.Doc) map[string]any {
	return map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"accessKey":       s.d.Cfg.S3AccessKey,
		"secretKey":       s.d.Cfg.S3SecretKey,
		"objectStorageId": str(doc["objectStorageId"]),
		"displayName":     str(doc["displayName"]),
		"region":          str(doc["region"]),
		"credentialId":    asInt(doc["_credentialId"]),
	}
}

func (s *Service) listCredentials(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	var out []map[string]any
	for _, d := range docs {
		if v := q.Get("objectStorageId"); v != "" && str(d["objectStorageId"]) != v {
			continue
		}
		if v := q.Get("region"); v != "" &&
			!strings.EqualFold(str(d["region"]), v) && !strings.EqualFold(str(d["_regionCode"]), v) {
			continue
		}
		out = append(out, s.credential(d))
	}
	httpx.List(w, r, out)
}

func (s *Service) getCredential(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("objectStorageId")
	raw := r.PathValue("credentialId")
	doc, ok, err := s.d.Store.Get(Coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	credID, parseErr := strconv.ParseInt(raw, 10, 64)
	if !ok || parseErr != nil || asInt(doc["_credentialId"]) != credID {
		httpx.Error(w, 404, "Entry Object Storage Credential not found by credentialId = "+raw)
		return
	}
	httpx.Single(w, 200, s.credential(doc),
		"/v1/users/"+r.PathValue("userId")+"/object-storages/"+id+"/credentials/"+raw)
}

func (s *Service) rotateCredential(w http.ResponseWriter, r *http.Request) {
	httpx.Error(w, 501, "S3 secret rotation is not emulated; the local gateway uses a fixed access/secret key pair")
}

func (s *Service) find(w http.ResponseWriter, r *http.Request) (string, store.Doc, bool) {
	id := strings.TrimSpace(r.PathValue("objectStorageId"))
	notFound := "Entry Object Storage not found by objectStorageId = " + id
	if id == "" {
		httpx.Error(w, 404, notFound)
		return "", nil, false
	}
	doc, ok, err := s.d.Store.Get(Coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return "", nil, false
	}
	if !ok {
		httpx.Error(w, 404, notFound)
		return "", nil, false
	}
	return id, doc, true
}

func (s *Service) existsInRegion(code string) bool {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		return false
	}
	for _, d := range docs {
		if strings.EqualFold(str(d["_regionCode"]), code) {
			return true
		}
	}
	return false
}

func (s *Service) nameTaken(name, except string) bool {
	docs, err := s.d.Store.List(Coll)
	if err != nil {
		return false
	}
	for _, d := range docs {
		if str(d["objectStorageId"]) == except {
			continue
		}
		if strings.EqualFold(str(d["displayName"]), name) {
			return true
		}
	}
	return false
}

func (s *Service) generatedName() string {
	docs, _ := s.d.Store.List(Coll)
	for n := len(docs) + 1; ; n++ {
		name := fmt.Sprintf("Object storage %d", n)
		if !s.nameTaken(name, "") {
			return name
		}
	}
}

func (s *Service) s3URL(code string) string {
	if s.d.Cfg.S3URL != "" {
		return s.d.Cfg.S3URL
	}
	return fallbackS3URL[code]
}

func (s *Service) s3TenantID() string {
	if s.d.Cfg.S3TenantID != "" {
		return s.d.Cfg.S3TenantID
	}
	sum := sha256.Sum256([]byte(s.d.Cfg.CustomerID))
	return hex.EncodeToString(sum[:16])
}

func lookupRegion(v string) (string, string, bool) {
	for code, name := range regions {
		if strings.EqualFold(code, v) || strings.EqualFold(name, v) {
			return code, name, true
		}
	}
	return "", "", false
}

func buildAutoScaling(b *autoScalingBody) (map[string]any, error) {
	state := "disabled"
	var limit float64
	var msg any
	if b != nil {
		if b.State != nil && strings.TrimSpace(*b.State) != "" {
			state = strings.ToLower(strings.TrimSpace(*b.State))
		}
		if b.SizeLimitTB != nil {
			limit = *b.SizeLimitTB
		}
		if b.ErrorMessage != nil {
			msg = *b.ErrorMessage
		}
	}
	switch state {
	case "enabled", "disabled", "error":
	default:
		return nil, fmt.Errorf("autoScaling.state must be one of: enabled, disabled, error")
	}
	if limit < 0 {
		return nil, fmt.Errorf("autoScaling.sizeLimitTB must not be less than 0")
	}
	return map[string]any{"state": state, "sizeLimitTB": limit, "errorMessage": msg}, nil
}

func validDisplayName(name string) string {
	if len(name) < 1 || len(name) > 255 {
		return "displayName must be between 1 and 255 characters"
	}
	return ""
}

func parseDate(v string) (time.Time, error) {
	for _, layout := range []string{dateFmt, time.RFC3339} {
		if t, err := time.Parse(layout, v); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid date %q", v)
}

func decodeOptional(r *http.Request, v any) error {
	if r.Body == nil {
		return nil
	}
	err := json.NewDecoder(r.Body).Decode(v)
	if err == io.EOF {
		return nil
	}
	return err
}

// newUUID returns a random RFC 4122 version 4 UUID.
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func asFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int64:
		return float64(n)
	case int:
		return float64(n)
	case json.Number:
		f, _ := n.Float64()
		return f
	}
	return 0
}

func asInt(v any) int64 { return int64(asFloat(v)) }

func str(v any) string {
	s, _ := v.(string)
	return s
}

func contains(v any, sub string) bool {
	return strings.Contains(strings.ToLower(str(v)), strings.ToLower(sub))
}
