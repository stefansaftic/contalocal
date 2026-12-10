// Package audit records an audit trail of successful state-changing API calls
// and serves the various /audits endpoints from it.
//
// Recording is done by a middleware that classifies each successful POST, PUT,
// PATCH or DELETE under /v1 by its path, so the individual services stay
// unaware of auditing. Entries carry the request body as changes.new (secret
// values redacted); changes.prev is not recorded.
package audit

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	coll    = "audits"
	timeFmt = "2006-01-02T15:04:05.000Z"
	// ownerID matches the user seeded by the users service.
	ownerID = "00000000-0000-4000-8000-0000000000aa"
)

// kinds lists the audit endpoints this service serves: path and filter params.
var kinds = []struct {
	name, path string
	filters    []string
}{
	{"tags", "/v1/tags/audits", []string{"tagId"}},
	{"assignments", "/v1/tags/assignments/audits", []string{"tagId", "resourceId"}},
	{"secrets", "/v1/secrets/audits", []string{"secretId"}},
	{"private-networks", "/v1/private-networks/audits", []string{"privateNetworkId"}},
	{"vips", "/v1/vips/audits", []string{"vipId"}},
	{"users", "/v1/users/audits", []string{"userId"}},
	{"roles", "/v1/roles/audits", []string{"roleId"}},
	{"firewalls", "/v1/firewalls/audits", []string{"firewallId"}},
	{"instances", "/v1/compute/instances/audits", []string{"instanceId"}},
	{"instance-actions", "/v1/compute/instances/actions/audits", []string{"instanceId"}},
	{"images", "/v1/compute/images/audits", []string{"imageId"}},
	{"snapshots", "/v1/compute/snapshots/audits", []string{"instanceId", "snapshotId"}},
	{"dns-zones", "/v1/dns/zones/audits", []string{"zoneName"}},
	{"dns-records", "/v1/dns/records/audits", []string{"zoneName", "recordId"}},
	{"object-storages", "/v1/object-storages/audits", []string{"objectStorageId"}},
	{"domains", "/v1/domains/audits", []string{"domain"}},
	{"handles", "/v1/domains/handles/audits", []string{"handleId"}},
}

type Service struct {
	d  server.Deps
	mu sync.Mutex
}

func New() *Service { return &Service{} }

func (*Service) Name() string { return "audits" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	for _, k := range kinds {
		name, filters := k.name, k.filters
		r.Handle("GET", k.path, func(w http.ResponseWriter, req *http.Request) { s.list(w, req, name, filters) })
	}
}

// ---- classification ----

type event struct {
	kind, action string
	ids          map[string]string // audit field -> value, taken from the path
	bodyField    string            // set on create: take this id from the response
	change       map[string]any    // extra data merged into changes.new
	cancel       bool              // action depends on whether the instance still exists
	vipIP        string            // resolve vipId from the stored VIP
}

func actionFor(method string) string {
	switch method {
	case http.MethodPost:
		return "CREATED"
	case http.MethodDelete:
		return "DELETED"
	}
	return "UPDATED"
}

func mutating(m string) bool {
	return m == http.MethodPost || m == http.MethodPut || m == http.MethodPatch || m == http.MethodDelete
}

var simple = map[string][2]string{ // first path segment -> {kind, id field}
	"tags": {"tags", "tagId"}, "secrets": {"secrets", "secretId"},
	"private-networks": {"private-networks", "privateNetworkId"},
	"users":            {"users", "userId"}, "roles": {"roles", "roleId"}, "firewalls": {"firewalls", "firewallId"},
}

func classify(m string, s []string) (event, bool) {
	n := len(s)
	if n == 0 || !mutating(m) {
		return event{}, false
	}
	edit := m == http.MethodPatch || m == http.MethodPut || m == http.MethodDelete
	if c, ok := simple[s[0]]; ok {
		switch {
		case n == 1 && m == http.MethodPost:
			return event{kind: c[0], action: "CREATED", bodyField: c[1]}, true
		case n == 2 && edit:
			return event{kind: c[0], action: actionFor(m), ids: map[string]string{c[1]: s[1]}}, true
		case s[0] == "tags" && n == 5 && s[2] == "assignments" && (m == http.MethodPost || m == http.MethodDelete):
			return event{kind: "assignments", action: actionFor(m),
				ids: map[string]string{"tagId": s[1], "resourceType": s[3], "resourceId": s[4]}}, true
		case (s[0] == "private-networks" || s[0] == "firewalls") && n == 4 && s[2] == "instances" && m != http.MethodPut:
			op := "assign"
			if m == http.MethodDelete {
				op = "unassign"
			}
			return event{kind: c[0], action: "UPDATED", ids: map[string]string{c[1]: s[1]},
				change: map[string]any{"operation": op, "instanceId": toID(s[3])}}, true
		case s[0] == "users" && n == 3 && m == http.MethodPost:
			return event{kind: "users", action: "UPDATED", ids: map[string]string{"userId": s[1]},
				change: map[string]any{"operation": s[2]}}, true
		}
		return event{}, false
	}
	switch s[0] {
	case "vips":
		if n == 4 && (m == http.MethodPost || m == http.MethodDelete) {
			op := "assign"
			if m == http.MethodDelete {
				op = "unassign"
			}
			return event{kind: "vips", action: "UPDATED", vipIP: s[1],
				change: map[string]any{"operation": op, "resourceType": s[2], "resourceId": toID(s[3])}}, true
		}
	case "compute":
		if n < 2 {
			break
		}
		switch s[1] {
		case "images":
			switch {
			case n == 2 && m == http.MethodPost:
				return event{kind: "images", action: "CREATED", bodyField: "imageId"}, true
			case n == 3 && edit:
				return event{kind: "images", action: actionFor(m), ids: map[string]string{"imageId": s[2]}}, true
			}
		case "instances":
			return classifyInstance(m, s, edit)
		}
	case "dns":
		if n < 2 {
			break
		}
		switch {
		case n == 2 && s[1] == "zones" && m == http.MethodPost:
			return event{kind: "dns-zones", action: "CREATED", bodyField: "zoneName"}, true
		case n == 3 && s[1] == "zones" && m == http.MethodDelete:
			return event{kind: "dns-zones", action: "DELETED", ids: map[string]string{"zoneName": s[2]}}, true
		case n == 4 && s[1] == "zones" && s[3] == "records" && m == http.MethodPost:
			return event{kind: "dns-records", action: "CREATED", bodyField: "recordId",
				ids: map[string]string{"zoneName": s[2]}}, true
		case n == 5 && s[1] == "zones" && s[3] == "records" && s[4] != "bulk" &&
			(m == http.MethodPatch || m == http.MethodDelete):
			return event{kind: "dns-records", action: actionFor(m),
				ids: map[string]string{"zoneName": s[2], "recordId": s[4]}}, true
		}
	case "object-storages":
		id := func(i int) map[string]string { return map[string]string{"objectStorageId": s[i]} }
		switch {
		case n == 1 && m == http.MethodPost:
			return event{kind: "object-storages", action: "CREATED", bodyField: "objectStorageId"}, true
		case n == 2 && edit:
			return event{kind: "object-storages", action: actionFor(m), ids: id(1)}, true
		case n == 3 && s[2] == "resize" && m == http.MethodPost:
			return event{kind: "object-storages", action: "UPDATED", ids: id(1)}, true
		case n == 3 && s[2] == "cancel" && m == http.MethodPatch:
			return event{kind: "object-storages", action: "UPDATED", ids: id(1),
				change: map[string]any{"operation": "cancel"}}, true
		}
	case "domains":
		dom := func(i int) map[string]string { return map[string]string{"domain": strings.ToLower(s[i])} }
		switch {
		case n == 1 && m == http.MethodPost:
			return event{kind: "domains", action: "CREATED", bodyField: "domain"}, true
		case n == 2 && m == http.MethodPatch:
			return event{kind: "domains", action: "UPDATED", ids: dom(1)}, true
		case n == 3 && m == http.MethodPost &&
			(s[2] == "cancel" || s[2] == "generate-auth-code" || s[2] == "revoke-cancellation" || s[2] == "transfer-out"):
			return event{kind: "domains", action: "UPDATED", ids: dom(1),
				change: map[string]any{"operation": s[2]}}, true
		case n == 3 && m == http.MethodDelete && s[2] == "transfer-out":
			return event{kind: "domains", action: "UPDATED", ids: dom(1),
				change: map[string]any{"operation": "revoke-transfer-out"}}, true
		case n == 2 && s[1] == "handles" && m == http.MethodPost:
			return event{kind: "handles", action: "CREATED", bodyField: "handleId"}, true
		case n == 3 && s[1] == "handles" && m == http.MethodPut:
			return event{kind: "handles", action: "UPDATED", ids: map[string]string{"handleId": s[2]}}, true
		case n == 3 && s[1] == "handles" && m == http.MethodDelete:
			return event{kind: "handles", action: "DELETED", ids: map[string]string{"handleId": s[2]}}, true
		case n == 4 && s[1] == "handles" && s[3] == "default" && m == http.MethodPatch:
			return event{kind: "handles", action: "UPDATED", ids: map[string]string{"handleId": s[2]},
				change: map[string]any{"operation": "set-default"}}, true
		}
	}
	return event{}, false
}

func classifyInstance(m string, s []string, edit bool) (event, bool) {
	n := len(s)
	inst := func(i int) map[string]string { return map[string]string{"instanceId": s[i]} }
	switch {
	case n == 2 && m == http.MethodPost:
		return event{kind: "instances", action: "CREATED", bodyField: "instanceId"}, true
	case n == 3 && (m == http.MethodPatch || m == http.MethodPut):
		return event{kind: "instances", action: "UPDATED", ids: inst(2)}, true
	case n == 4 && m == http.MethodPost && s[3] == "cancel":
		return event{kind: "instances", action: "UPDATED", ids: inst(2), cancel: true}, true
	case n == 4 && m == http.MethodPost && s[3] == "upgrade":
		return event{kind: "instances", action: "UPDATED", ids: inst(2)}, true
	case n == 4 && m == http.MethodPost && s[3] == "regionChange":
		return event{kind: "instances", action: "UPDATED", ids: inst(2)}, true
	case n == 5 && m == http.MethodPost && s[3] == "actions":
		return event{kind: "instance-actions", action: "CREATED", ids: inst(2), change: map[string]any{"action": s[4]}}, true
	case n == 4 && m == http.MethodPost && s[3] == "snapshots":
		return event{kind: "snapshots", action: "CREATED", ids: inst(2), bodyField: "snapshotId"}, true
	case n == 5 && edit && m != http.MethodPut && s[3] == "snapshots":
		return event{kind: "snapshots", action: actionFor(m),
			ids: map[string]string{"instanceId": s[2], "snapshotId": s[4]}}, true
	case n == 6 && m == http.MethodPost && s[3] == "snapshots" && s[5] == "rollback":
		return event{kind: "snapshots", action: "UPDATED",
			ids: map[string]string{"instanceId": s[2], "snapshotId": s[4]}, change: map[string]any{"operation": "rollback"}}, true
	}
	return event{}, false
}

// toID renders numeric ids as JSON integers, everything else as strings.
func toID(v string) any {
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return n
	}
	return v
}

// ---- previous state ----

// prevRef maps an audit kind to the collection and id fields of its document,
// so the stored resource can be snapshotted before a change.
type prevRef struct {
	coll  string
	parts []string
	lower bool
}

var prevRefs = map[string]prevRef{
	"tags":             {"tags", []string{"tagId"}, false},
	"secrets":          {"secrets", []string{"secretId"}, false},
	"private-networks": {"private_networks", []string{"privateNetworkId"}, false},
	"vips":             {"vips", []string{"vipId"}, false},
	"users":            {"users", []string{"userId"}, false},
	"roles":            {"roles", []string{"roleId"}, false},
	"firewalls":        {"firewalls", []string{"firewallId"}, false},
	"instances":        {"instances", []string{"instanceId"}, false},
	"images":           {"images", []string{"imageId"}, false},
	"snapshots":        {"snapshots", []string{"instanceId", "snapshotId"}, false},
	"dns-zones":        {"dns-zones", []string{"zoneName"}, false},
	"dns-records":      {"dns-records", []string{"recordId"}, false},
	"object-storages":  {"object-storages", []string{"objectStorageId"}, false},
	"domains":          {"domains", []string{"domain"}, true},
	"handles":          {"handles", []string{"handleId"}, false},
}

// snapshot returns the stored resource as it was before the request, or nil.
func (s *Service) snapshot(ev event) store.Doc {
	ref, ok := prevRefs[ev.kind]
	if !ok || ev.action == "CREATED" || len(ev.ids) == 0 {
		return nil
	}
	parts := make([]string, 0, len(ref.parts))
	for _, f := range ref.parts {
		v := ev.ids[f]
		if v == "" {
			return nil
		}
		if ref.lower {
			v = strings.ToLower(v)
		}
		parts = append(parts, v)
	}
	d, ok, err := s.d.Store.Get(ref.coll, strings.Join(parts, "/"))
	if err != nil || !ok {
		return nil
	}
	return cloneDoc(httpx.Public(d))
}

// cloneDoc deep-copies a document so redaction cannot mutate stored nested maps.
func cloneDoc(d store.Doc) store.Doc {
	raw, err := json.Marshal(d)
	if err != nil {
		return d
	}
	var out store.Doc
	if json.Unmarshal(raw, &out) != nil {
		return d
	}
	return out
}

// ---- recording ----

type recorder struct {
	http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (r *recorder) WriteHeader(c int) { r.status = c; r.ResponseWriter.WriteHeader(c) }
func (r *recorder) Write(b []byte) (int, error) {
	if r.body.Len() < 1<<20 {
		r.body.Write(b)
	}
	return r.ResponseWriter.Write(b)
}

// Wrap implements server.Middleware.
func (s *Service) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/v1/")
		if !mutating(r.Method) || path == r.URL.Path {
			next.ServeHTTP(w, r)
			return
		}
		ev, ok := classify(r.Method, strings.Split(strings.Trim(path, "/"), "/"))
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		var reqBody []byte
		if r.Body != nil {
			reqBody, _ = io.ReadAll(io.LimitReader(r.Body, 1<<20))
			r.Body = io.NopCloser(bytes.NewReader(reqBody))
		}
		prev := s.snapshot(ev)
		rec := &recorder{ResponseWriter: w, status: 200}
		next.ServeHTTP(rec, r)
		if rec.status >= 200 && rec.status < 300 {
			s.record(r, ev, reqBody, rec.body.Bytes(), prev)
		}
	})
}

var redact = map[string]bool{"value": true, "rootPassword": true, "password": true, "secret": true}

func scrub(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if redact[k] {
				t[k] = "***"
			} else {
				t[k] = scrub(x)
			}
		}
	case []any:
		for i, x := range t {
			t[i] = scrub(x)
		}
	}
	return v
}

func (s *Service) record(r *http.Request, ev event, reqBody, resp []byte, prev store.Doc) {
	ids := map[string]any{}
	for k, v := range ev.ids {
		ids[k] = toID(v)
	}
	if ev.bodyField != "" {
		var env struct {
			Data []map[string]any `json:"data"`
		}
		if json.Unmarshal(resp, &env) != nil || len(env.Data) == 0 || env.Data[0][ev.bodyField] == nil {
			return
		}
		v := env.Data[0][ev.bodyField]
		if f, ok := v.(float64); ok {
			v = int64(f)
		}
		ids[ev.bodyField] = v
	}
	if ev.vipIP != "" {
		d, ok, _ := s.d.Store.Get("vips", ev.vipIP)
		if !ok {
			return
		}
		ids["vipId"] = d["vipId"]
	}
	action := ev.action
	if ev.cancel { // cancelling today removes the instance; a future cancel date only records it
		if _, still, _ := s.d.Store.Get("instances", fmt.Sprint(ids["instanceId"])); !still {
			action = "DELETED"
		}
	}
	next := map[string]any{}
	var parsed any
	if len(reqBody) > 0 && json.Unmarshal(reqBody, &parsed) == nil {
		if m, ok := scrub(parsed).(map[string]any); ok {
			next = m
		}
	}
	for k, v := range ev.change {
		next[k] = v
	}
	changes := map[string]any{}
	if len(next) > 0 && action != "DELETED" {
		changes["new"] = next
	}
	if prev != nil && action != "CREATED" {
		changes["prev"] = scrub(prev)
	}
	trace := r.Header.Get("x-trace-id")
	if trace == "" {
		trace = newUUID()
	}

	changedBy, username := ownerID, s.d.Cfg.APIUser
	if s.d.Auth != nil {
		if sub, ok := s.d.Auth.Subject(r); ok {
			if users, err := s.d.Store.List("users"); err == nil {
				for _, u := range users {
					if strings.EqualFold(fmt.Sprint(u["email"]), sub) || fmt.Sprint(u["userId"]) == sub {
						changedBy, username = fmt.Sprint(u["userId"]), fmt.Sprint(u["email"])
						break
					}
				}
			}
		}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	n, err := s.d.Store.NextID(coll)
	if err != nil {
		return
	}
	doc := store.Doc{
		"_kind": ev.kind, "id": n, "action": action, "timestamp": s.d.Now().UTC().Format(timeFmt),
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"changedBy": changedBy, "username": username,
		"requestId": r.Header.Get("x-request-id"), "traceId": trace, "changes": changes,
	}
	for k, v := range ids {
		doc[k] = v
	}
	_ = s.d.Store.Put(coll, strconv.FormatInt(n, 10), doc)
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// ---- queries ----

func render(v any) string {
	if f, ok := v.(float64); ok {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return fmt.Sprint(v)
}

func parseTime(v string) (time.Time, bool) {
	for _, l := range []string{time.RFC3339Nano, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(l, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func (s *Service) list(w http.ResponseWriter, r *http.Request, kind string, filters []string) {
	q := r.URL.Query()
	var from, to time.Time
	for _, p := range [][2]any{{"startDate", &from}, {"endDate", &to}} {
		if v := q.Get(p[0].(string)); v != "" {
			t, ok := parseTime(v)
			if !ok {
				httpx.Error(w, 400, p[0].(string)+" must be an ISO 8601 date or date-time")
				return
			}
			*(p[1].(*time.Time)) = t
		}
	}
	docs, err := s.d.Store.List(coll)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	var out []map[string]any
	for i := len(docs) - 1; i >= 0; i-- { // newest first
		d := docs[i]
		if d["_kind"] != kind {
			continue
		}
		if v := q.Get("requestId"); v != "" && d["requestId"] != v {
			continue
		}
		if v := q.Get("changedBy"); v != "" && d["changedBy"] != v {
			continue
		}
		skip := false
		for _, f := range filters {
			if v := q.Get(f); v != "" && render(d[f]) != v {
				skip = true
			}
		}
		if ts, ok := parseTime(fmt.Sprint(d["timestamp"])); ok {
			skip = skip || (!from.IsZero() && ts.Before(from)) || (!to.IsZero() && ts.After(to))
		}
		if !skip {
			out = append(out, httpx.Public(d))
		}
	}
	httpx.List(w, r, out)
}
