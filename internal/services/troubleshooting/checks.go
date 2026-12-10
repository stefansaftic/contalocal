package troubleshooting

import (
	"fmt"
	"net/http"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/store"
)

// evaluate derives a check result from the emulated state. Checks are normally
// executed by the provider's agent; here the instance store is the source of
// truth, so results are deterministic and need no network access.
func (s *Service) evaluate(tmpl checkTemplate, objectID string) (status, note, internalNote string) {
	inst, ok := s.instance(objectID)
	if !ok {
		return "failed", "Instance " + objectID + " was not found", "no instance with id " + objectID
	}
	state := str(inst["status"])
	switch tmpl.id {
	case 1:
		if state == "running" {
			return "successful", "Instance is running", "instance state: running"
		}
		return "failed", "Instance is " + state, "instance state: " + state
	case 2:
		if state != "running" {
			return "skipped", "Skipped because the instance is not running", "instance state: " + state
		}
		if n := s.snapshotCount(objectID); n > 0 {
			return "successful", fmt.Sprintf("%d snapshot(s) available", n), fmt.Sprintf("snapshots: %d", n)
		}
		return "warn", "No snapshot available", "snapshots: 0"
	case 3:
		if state != "running" {
			return "skipped", "Skipped because the instance is not running", "instance state: " + state
		}
		if s.firewallAssigned(objectID) {
			return "successful", "A firewall is assigned", "firewall: assigned"
		}
		return "warn", "No firewall is assigned", "firewall: none"
	}
	return "skipped", "No implementation for this check template", "unknown check template " + str(tmpl.id)
}

func remedySummaries(ids []int64) []any {
	out := make([]any, 0, len(ids))
	for _, id := range ids {
		if t, ok := remedyTemplateByID(id); ok {
			out = append(out, map[string]any{"id": t.id, "name": t.name, "description": t.description})
		}
	}
	return out
}

func (s *Service) newCheck(tmpl checkTemplate, objectType, objectID string, collectionID int64, now time.Time) (store.Doc, error) {
	started := time.Now()
	status, note, internalNote := s.evaluate(tmpl, objectID)
	id, err := s.d.Store.NextID(collChecks)
	if err != nil {
		return nil, err
	}
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"checkId": id, "checkCollectionId": nil, "checkTemplateId": tmpl.id,
		"name": tmpl.name, "status": status, "note": note, "internalNote": internalNote,
		"internal": false, "objectType": objectType, "objectId": objectID,
		"durationMs":      time.Since(started).Milliseconds(),
		"remedyTemplates": remedySummaries(tmpl.remedyIDs),
		"createdDate":     now.Format(timeFmt), "modifiedDate": now.Format(timeFmt),
	}
	if collectionID > 0 {
		doc["checkCollectionId"] = collectionID
	}
	if err := s.d.Store.Put(collChecks, key(id), doc); err != nil {
		return nil, err
	}
	return doc, nil
}

func (s *Service) listChecks(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collChecks)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	out := make([]map[string]any, 0, len(docs))
	for _, d := range docs {
		if v := q.Get("objectType"); v != "" && str(d["objectType"]) != v {
			continue
		}
		if v := q.Get("objectId"); v != "" && str(d["objectId"]) != v {
			continue
		}
		if v := q.Get("status"); v != "" && str(d["status"]) != v {
			continue
		}
		if v := q.Get("checkCollectionId"); v != "" && str(d["checkCollectionId"]) != v {
			continue
		}
		if v := q.Get("checkTemplateId"); v != "" && str(d["checkTemplateId"]) != v {
			continue
		}
		if !inWindow(str(d["createdDate"]), q, "creation") || !inWindow(str(d["modifiedDate"]), q, "modification") {
			continue
		}
		out = append(out, httpx.Public(d))
	}
	newestFirst(out, "checkId")
	httpx.List(w, r, out)
}

func (s *Service) createCheck(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectType        *string `json:"objectType"`
		ObjectID          *string `json:"objectId"`
		CheckTemplateID   *int64  `json:"checkTemplateId"`
		CheckCollectionID *int64  `json:"checkCollectionId"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.CheckTemplateID == nil {
		httpx.ErrorMessages(w, 400, []string{"checkTemplateId should not be empty"})
		return
	}
	var objectType, objectID string
	if b.ObjectType != nil {
		objectType = *b.ObjectType
	}
	if b.ObjectID != nil {
		objectID = *b.ObjectID
	}
	if msgs := validateObject(objectType, objectID); len(msgs) > 0 {
		httpx.ErrorMessages(w, 400, msgs)
		return
	}
	tmpl, ok := checkTemplateByID(*b.CheckTemplateID)
	if !ok {
		httpx.ErrorMessages(w, 400, []string{"checkTemplateId must be an existing check template"})
		return
	}
	var collectionID int64
	if b.CheckCollectionID != nil {
		collectionID = *b.CheckCollectionID
		if _, exists, _ := s.d.Store.Get(collCollections, key(collectionID)); !exists {
			httpx.ErrorMessages(w, 400, []string{"checkCollectionId must be an existing check collection"})
			return
		}
	}
	doc, err := s.newCheck(tmpl, objectType, objectID, collectionID, s.now())
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), s.link("checks", doc["checkId"]))
}

func (s *Service) getCheck(w http.ResponseWriter, r *http.Request) {
	d, ok := s.find(w, collChecks, r.PathValue("checkId"), "Check", "checkId")
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(d), s.link("checks", d["checkId"]))
}

func (s *Service) cancelCheck(w http.ResponseWriter, r *http.Request) {
	if !decodeCancel(w, r) {
		return
	}
	d, ok := s.find(w, collChecks, r.PathValue("checkId"), "Check", "checkId")
	if !ok {
		return
	}
	d["status"] = "cancelled"
	d["modifiedDate"] = s.now().Format(timeFmt)
	if err := s.d.Store.Put(collChecks, key(asInt(d["checkId"])), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), s.link("checks", d["checkId"]))
}
