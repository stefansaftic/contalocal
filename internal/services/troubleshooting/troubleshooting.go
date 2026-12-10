// Package troubleshooting implements /v1/troubleshooting: checks, check
// collections, remedies and the check-collection templates they reference.
//
// The real service is a provider-internal agent. The emulator keeps the same
// state machine and response shapes, but evaluates checks synchronously against
// the emulated instance state (instead of queuing them for an agent) and records
// remedies without executing them.
package troubleshooting

import (
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stefansaftic/contalocal/internal/catalog"
	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	collChecks      = "troubleshooting-checks"
	collCollections = "troubleshooting-check-collections"
	collRemedies    = "troubleshooting-remedies"
	// collFirewalls mirrors the collection owned by internal/services/firewalls.
	collFirewalls = "firewalls"

	timeFmt       = "2006-01-02T15:04:05.000Z"
	objectVServer = "vserver"
)

type Service struct{ d server.Deps }

func New() *Service { return &Service{} }

func (*Service) Name() string { return "troubleshooting" }

func (s *Service) Register(r *server.Router, d server.Deps) {
	s.d = d
	r.Handle("GET", "/v1/troubleshooting/checks", s.listChecks)
	r.Handle("POST", "/v1/troubleshooting/checks", s.createCheck)
	r.Handle("GET", "/v1/troubleshooting/checks/{checkId}", s.getCheck)
	r.Handle("PATCH", "/v1/troubleshooting/checks/{checkId}", s.cancelCheck)
	r.Handle("GET", "/v1/troubleshooting/check-collections", s.listCollections)
	r.Handle("POST", "/v1/troubleshooting/check-collections", s.createCollection)
	r.Handle("GET", "/v1/troubleshooting/check-collections/{checkCollectionId}", s.getCollection)
	r.Handle("PATCH", "/v1/troubleshooting/check-collections/{checkCollectionId}", s.cancelCollection)
	r.Handle("GET", "/v1/troubleshooting/check-collection-templates", s.listCollectionTemplates)
	r.Handle("GET", "/v1/troubleshooting/check-collection-templates/{checkCollectionTemplateId}", s.getCollectionTemplate)
	r.Handle("GET", "/v1/troubleshooting/remedies", s.listRemedies)
	r.Handle("POST", "/v1/troubleshooting/remedies", s.createRemedy)
	r.Handle("GET", "/v1/troubleshooting/remedies/{remedyId}", s.getRemedy)
	r.Handle("PATCH", "/v1/troubleshooting/remedies/{remedyId}", s.cancelRemedy)
}

func key(id int64) string { return strconv.FormatInt(id, 10) }

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	case int:
		return strconv.Itoa(t)
	}
	return fmt.Sprint(v)
}

func asInt(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int64:
		return n
	case int:
		return int64(n)
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

func (s *Service) now() time.Time { return s.d.Now().UTC() }

func (s *Service) link(kind string, id any) string {
	return "/v1/troubleshooting/" + kind + "/" + str(id)
}

// validateObject checks the objectType enum and the required object id.
func validateObject(objectType, objectID string) []string {
	var msgs []string
	if objectType != objectVServer {
		msgs = append(msgs, "objectType must be one of the following values: vserver")
	}
	if strings.TrimSpace(objectID) == "" {
		msgs = append(msgs, "objectId should not be empty")
	}
	return msgs
}

// instance returns the stored instance for an objectId, if it exists.
func (s *Service) instance(objectID string) (store.Doc, bool) {
	id, err := strconv.ParseInt(strings.TrimSpace(objectID), 10, 64)
	if err != nil {
		return nil, false
	}
	d, ok, err := s.d.Store.Get(catalog.CollInstances, key(id))
	if err != nil || !ok {
		return nil, false
	}
	return d, true
}

func (s *Service) snapshotCount(objectID string) int {
	id, err := strconv.ParseInt(strings.TrimSpace(objectID), 10, 64)
	if err != nil {
		return 0
	}
	docs, err := s.d.Store.List(catalog.CollSnapshots)
	if err != nil {
		return 0
	}
	n := 0
	for _, d := range docs {
		if asInt(d["instanceId"]) == id {
			n++
		}
	}
	return n
}

func (s *Service) firewallAssigned(objectID string) bool {
	id, err := strconv.ParseInt(strings.TrimSpace(objectID), 10, 64)
	if err != nil {
		return false
	}
	docs, err := s.d.Store.List(collFirewalls)
	if err != nil {
		return false
	}
	for _, d := range docs {
		members, _ := d["_members"].([]any)
		for _, m := range members {
			if asInt(m) == id {
				return true
			}
		}
	}
	return false
}

// find returns a stored document by id, writing the real 404 body when missing.
func (s *Service) find(w http.ResponseWriter, coll, id, label, idField string) (store.Doc, bool) {
	if id == "" {
		httpx.Error(w, 404, "Entry "+label+" not found")
		return nil, false
	}
	d, ok, err := s.d.Store.Get(coll, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry "+label+" not found by "+idField+" = "+id)
		return nil, false
	}
	return d, true
}

type cancelBody struct {
	Status *string `json:"status"`
}

// decodeCancel accepts only {"status":"cancelled"}, as the real API does.
func decodeCancel(w http.ResponseWriter, r *http.Request) bool {
	var b cancelBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return false
	}
	if b.Status == nil || *b.Status != "cancelled" {
		httpx.ErrorMessages(w, 400, []string{"status must be cancelled"})
		return false
	}
	return true
}

func parseQueryTime(v string) (time.Time, bool) {
	for _, l := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if t, err := time.Parse(l, v); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// inWindow applies the creation/modification time filters of the API.
func inWindow(ts string, q url.Values, prefix string) bool {
	t, err := time.Parse(timeFmt, ts)
	if err != nil {
		return true
	}
	if v := q.Get(prefix + "StartTime"); v != "" {
		if from, ok := parseQueryTime(v); ok && t.Before(from) {
			return false
		}
	}
	if v := q.Get(prefix + "EndTime"); v != "" {
		if to, ok := parseQueryTime(v); ok && t.After(to) {
			return false
		}
	}
	return true
}

// newestFirst orders results like the real list endpoints: newest first.
func newestFirst(items []map[string]any, idField string) {
	sort.SliceStable(items, func(i, j int) bool {
		a, b := str(items[i]["createdDate"]), str(items[j]["createdDate"])
		if a != b {
			return a > b
		}
		return asInt(items[i][idField]) > asInt(items[j][idField])
	})
}

// excludedStatuses reads excludeCheckStatuses, which accepts repeated values
// and comma-separated values.
func excludedStatuses(q url.Values) map[string]bool {
	out := map[string]bool{}
	for _, raw := range q["excludeCheckStatuses"] {
		for _, v := range strings.Split(raw, ",") {
			if v = strings.TrimSpace(v); v != "" {
				out[v] = true
			}
		}
	}
	return out
}
