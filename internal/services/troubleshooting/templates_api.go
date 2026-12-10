package troubleshooting

import (
	"net/http"
	"strconv"

	"github.com/stefansaftic/contalocal/internal/httpx"
)

func renderTemplateNodes(nodes []templateNode) []any {
	out := make([]any, 0, len(nodes))
	for _, n := range nodes {
		m := map[string]any{
			"checkTemplateId": n.checkTemplateID,
			"runConcurrent":   n.runConcurrent,
			"ignoreErrors":    n.ignoreErrors,
		}
		if tmpl, ok := checkTemplateByID(n.checkTemplateID); ok {
			m["remedyTemplates"] = remedySummaries(tmpl.remedyIDs)
		}
		if len(n.children) > 0 {
			m["checkTemplates"] = renderTemplateNodes(n.children)
		}
		out = append(out, m)
	}
	return out
}

func (s *Service) templateView(t collectionTemplate) map[string]any {
	return map[string]any{
		"tenantId": s.d.Cfg.TenantID, "customerId": s.d.Cfg.CustomerID,
		"checkCollectionTemplateId": t.id, "name": t.name, "description": t.description,
		"internal": false, "objectType": objectVServer,
		"checkTemplates": renderTemplateNodes(t.checks),
		"createdDate":    templateCreated, "modifiedDate": templateModified,
	}
}

func (s *Service) listCollectionTemplates(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	out := make([]map[string]any, 0, len(collectionTemplates))
	for _, t := range collectionTemplates {
		if v := q.Get("objectType"); v != "" && v != objectVServer {
			continue
		}
		if !inWindow(templateCreated, q, "creation") || !inWindow(templateModified, q, "modification") {
			continue
		}
		out = append(out, s.templateView(t))
	}
	httpx.List(w, r, out)
}

func (s *Service) getCollectionTemplate(w http.ResponseWriter, r *http.Request) {
	raw := r.PathValue("checkCollectionTemplateId")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		httpx.Error(w, 404, "Entry Check Collection Template not found by checkCollectionTemplateId = "+raw)
		return
	}
	t, ok := collectionTemplateByID(id)
	if !ok {
		httpx.Error(w, 404, "Entry Check Collection Template not found by checkCollectionTemplateId = "+raw)
		return
	}
	httpx.Single(w, 200, s.templateView(t), s.link("check-collection-templates", id))
}
