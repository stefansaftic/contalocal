package troubleshooting

import (
	"net/http"
	"time"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/store"
)

// remedyNote returns the customer-facing and internal translation keys for a
// remedy. They follow the enums in the published schema.
func (s *Service) remedyNote(tmpl remedyTemplate, objectID string) (status, note, internalNote string) {
	if _, ok := s.instance(objectID); !ok {
		return "failed", "fail_remedy_failed", "remedy_internal_error_internal"
	}
	switch tmpl.id {
	case 1:
		return "successful", "instance_reboot_successful", "instance_reboot_successful_internal"
	case 3:
		return "successful", "instance_firewall_detach_successful", "instance_firewall_detach_successful_internal"
	}
	return "successful", "success_remedy_successful", ""
}

func (s *Service) createRemedy(w http.ResponseWriter, r *http.Request) {
	var b struct {
		ObjectType         *string `json:"objectType"`
		ObjectID           *string `json:"objectId"`
		RemedyTemplateID   *int64  `json:"remedyTemplateId"`
		RemedyCollectionID *int64  `json:"remedyCollectionId"`
	}
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if b.RemedyTemplateID == nil {
		httpx.ErrorMessages(w, 400, []string{"remedyTemplateId should not be empty"})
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
	tmpl, ok := remedyTemplateByID(*b.RemedyTemplateID)
	if !ok {
		httpx.ErrorMessages(w, 400, []string{"remedyTemplateId must be an existing remedy template"})
		return
	}
	started := time.Now()
	status, note, internalNote := s.remedyNote(tmpl, objectID)
	id, err := s.d.Store.NextID(collRemedies)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	now := s.now()
	doc := store.Doc{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"remedyId": id, "remedyCollectionId": nil, "remedyTemplateId": tmpl.id,
		"name": tmpl.label, "note": note, "internalNote": internalNote,
		"internal": false, "objectType": objectType, "objectId": objectID,
		"durationMs":  time.Since(started).Milliseconds(),
		"createdDate": now.Format(timeFmt), "modifiedDate": now.Format(timeFmt),
		"status": status,
	}
	if b.RemedyCollectionID != nil && *b.RemedyCollectionID > 0 {
		doc["remedyCollectionId"] = *b.RemedyCollectionID
	}
	if err := s.d.Store.Put(collRemedies, key(id), doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), s.link("remedies", id))
}

func (s *Service) listRemedies(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collRemedies)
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
		if v := q.Get("remedyCollectionId"); v != "" && str(d["remedyCollectionId"]) != v {
			continue
		}
		if v := q.Get("remedyTemplateId"); v != "" && str(d["remedyTemplateId"]) != v {
			continue
		}
		if !inWindow(str(d["createdDate"]), q, "creation") || !inWindow(str(d["modifiedDate"]), q, "modification") {
			continue
		}
		out = append(out, httpx.Public(d))
	}
	newestFirst(out, "remedyId")
	httpx.List(w, r, out)
}

func (s *Service) getRemedy(w http.ResponseWriter, r *http.Request) {
	d, ok := s.find(w, collRemedies, r.PathValue("remedyId"), "Remedy", "remedyId")
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(d), s.link("remedies", d["remedyId"]))
}

func (s *Service) cancelRemedy(w http.ResponseWriter, r *http.Request) {
	if !decodeCancel(w, r) {
		return
	}
	d, ok := s.find(w, collRemedies, r.PathValue("remedyId"), "Remedy", "remedyId")
	if !ok {
		return
	}
	d["status"] = "cancelled"
	d["modifiedDate"] = s.now().Format(timeFmt)
	if err := s.d.Store.Put(collRemedies, key(asInt(d["remedyId"])), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), s.link("remedies", d["remedyId"]))
}
