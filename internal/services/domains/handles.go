package domains

import (
	"fmt"
	"net/http"
	"net/mail"
	"strconv"
	"strings"

	"github.com/stefansaftic/contalocal/internal/httpx"
	"github.com/stefansaftic/contalocal/internal/server"
	"github.com/stefansaftic/contalocal/internal/store"
)

const (
	collHandles = "handles"
	collDomains = "domains"
)

type address struct {
	Street       *string `json:"street"`
	StreetNumber *string `json:"streetNumber"`
	City         *string `json:"city"`
	Country      *string `json:"country"`
	ZipCode      *string `json:"zipCode"`
	Siret        *string `json:"siret"`
	Region       *string `json:"region"`
}

type phone struct {
	Prefix *string `json:"prefix"`
	Number *string `json:"number"`
}

type birthInfo struct {
	Date    *string `json:"date"`
	City    *string `json:"city"`
	ZipCode *string `json:"zipCode"`
	Country *string `json:"country"`
}

type handleBody struct {
	HandleType   *string    `json:"handleType"`
	FirstName    *string    `json:"firstName"`
	LastName     *string    `json:"lastName"`
	Organization *string    `json:"organization"`
	Email        *string    `json:"email"`
	Gender       *string    `json:"gender"`
	BirthInfo    *birthInfo `json:"birthInfo"`
	Address      *address   `json:"address"`
	Phone        *phone     `json:"phone"`
	Fax          *phone     `json:"fax"`
}

var (
	handleTypes = map[string]bool{"person": true, "organization": true}
	genders     = map[string]bool{"male": true, "female": true, "na": true}
)

func nonEmpty(p *string, min, max int, name string) string {
	if p == nil || len(*p) < min || len(*p) > max {
		return fmt.Sprintf("%s must be between %d and %d characters", name, min, max)
	}
	return ""
}

func checkAddress(a *address, required bool) string {
	if a == nil {
		if required {
			return "address is required"
		}
		return ""
	}
	for _, f := range []struct {
		p    *string
		max  int
		name string
	}{
		{a.Street, 255, "address.street"},
		{a.StreetNumber, 255, "address.streetNumber"},
		{a.City, 100, "address.city"},
		{a.Country, 100, "address.country"},
		{a.ZipCode, 50, "address.zipCode"},
	} {
		if f.p == nil || len(*f.p) < 1 || len(*f.p) > f.max {
			return f.name + " is required"
		}
	}
	return ""
}

func checkPhone(p *phone, required bool, name string) string {
	if p == nil {
		if required {
			return name + " is required"
		}
		return ""
	}
	if p.Prefix == nil || len(*p.Prefix) < 1 || len(*p.Prefix) > 5 {
		return name + ".prefix must be between 1 and 5 characters"
	}
	if p.Number == nil || len(*p.Number) < 1 || len(*p.Number) > 50 {
		return name + ".number must be between 1 and 50 characters"
	}
	return ""
}

func validEmail(e string) bool {
	a, err := mail.ParseAddress(e)
	return err == nil && a.Address == e && strings.Contains(e, "@") && strings.Contains(e[strings.Index(e, "@"):], ".")
}

func (s *Service) validateHandle(b *handleBody, create bool) string {
	if b.HandleType == nil || !handleTypes[*b.HandleType] {
		if create || b.HandleType != nil {
			return "handleType must be one of: person, organization"
		}
	}
	if create || b.FirstName != nil {
		if m := nonEmpty(b.FirstName, 1, 255, "firstName"); m != "" {
			return m
		}
	}
	if create || b.LastName != nil {
		if m := nonEmpty(b.LastName, 1, 255, "lastName"); m != "" {
			return m
		}
	}
	if b.Organization != nil && (len(*b.Organization) < 1 || len(*b.Organization) > 255) {
		return "organization must be between 1 and 255 characters"
	}
	if create || b.Email != nil {
		if b.Email == nil || len(*b.Email) > 255 || !validEmail(*b.Email) {
			return "email must be a valid email address"
		}
	}
	if create || b.Gender != nil {
		if b.Gender == nil || !genders[*b.Gender] {
			return "gender must be one of: male, female, na"
		}
	}
	if m := checkAddress(b.Address, create); m != "" {
		return m
	}
	if m := checkPhone(b.Phone, create, "phone"); m != "" {
		return m
	}
	if m := checkPhone(b.Fax, false, "fax"); m != "" {
		return m
	}
	return ""
}

func (b *handleBody) newDoc(d server.Deps, id string, isDefault bool) store.Doc {
	return store.Doc{
		"tenantId": d.Cfg.TenantID, "customerId": d.Cfg.CustomerID, "handleId": id,
		"handleType": deref(b.HandleType), "isDefault": isDefault,
		"firstName": deref(b.FirstName), "lastName": deref(b.LastName),
		"organization": deref(b.Organization), "email": deref(b.Email), "gender": deref(b.Gender),
		"birthInfo": birthObj(b.BirthInfo), "address": addressObj(b.Address),
		"phone": phoneObj(b.Phone), "fax": phoneObj(b.Fax),
	}
}

func (s *Service) applyHandle(b *handleBody, d store.Doc) {
	if b.HandleType != nil {
		d["handleType"] = *b.HandleType
	}
	if b.FirstName != nil {
		d["firstName"] = *b.FirstName
	}
	if b.LastName != nil {
		d["lastName"] = *b.LastName
	}
	if b.Organization != nil {
		d["organization"] = *b.Organization
	}
	if b.Email != nil {
		d["email"] = *b.Email
	}
	if b.Gender != nil {
		d["gender"] = *b.Gender
	}
	if b.BirthInfo != nil {
		d["birthInfo"] = birthObj(b.BirthInfo)
	}
	if b.Address != nil {
		d["address"] = addressObj(b.Address)
	}
	if b.Phone != nil {
		d["phone"] = phoneObj(b.Phone)
	}
	if b.Fax != nil {
		d["fax"] = phoneObj(b.Fax)
	}
}

func birthObj(b *birthInfo) any {
	if b == nil {
		return ""
	}
	m := map[string]any{}
	for k, v := range map[string]*string{"date": b.Date, "city": b.City, "zipCode": b.ZipCode, "country": b.Country} {
		if v != nil {
			m[k] = *v
		}
	}
	return m
}

func addressObj(a *address) any {
	if a == nil {
		return ""
	}
	m := map[string]any{}
	for k, v := range map[string]*string{
		"street": a.Street, "streetNumber": a.StreetNumber, "city": a.City,
		"country": a.Country, "zipCode": a.ZipCode, "siret": a.Siret, "region": a.Region,
	} {
		if v != nil {
			m[k] = *v
		}
	}
	return m
}

func phoneObj(p *phone) any {
	if p == nil {
		return ""
	}
	m := map[string]any{}
	if p.Prefix != nil {
		m["prefix"] = *p.Prefix
	}
	if p.Number != nil {
		m["number"] = *p.Number
	}
	return m
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (s *Service) listHandles(w http.ResponseWriter, r *http.Request) {
	docs, err := s.d.Store.List(collHandles)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	q := r.URL.Query()
	out := []map[string]any{}
	for _, d := range docs {
		if v := q.Get("handleType"); v != "" && str(d["handleType"]) != v {
			continue
		}
		if v := strings.ToLower(q.Get("search")); v != "" {
			hay := strings.ToLower(str(d["firstName"]) + " " + str(d["lastName"]) + " " + str(d["organization"]) + " " + str(d["email"]))
			if !strings.Contains(hay, v) {
				continue
			}
		}
		out = append(out, httpx.Public(d))
	}
	httpx.List(w, r, out)
}

func (s *Service) createHandle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b handleBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if m := s.validateHandle(&b, true); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	n, err := s.d.Store.NextID(collHandles)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	id := fmt.Sprintf("CA%06d", n)
	all, _ := s.d.Store.List(collHandles)
	doc := b.newDoc(s.d, id, len(all) == 0)
	if err := s.d.Store.Put(collHandles, id, doc); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 201, httpx.Public(doc), "/v1/domains/handles/"+id)
}

func (s *Service) findHandle(w http.ResponseWriter, r *http.Request) (store.Doc, bool) {
	return s.handleDoc(w, r.PathValue("handleId"))
}

func (s *Service) handleDoc(w http.ResponseWriter, id string) (store.Doc, bool) {
	d, ok, err := s.d.Store.Get(collHandles, id)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return nil, false
	}
	if !ok {
		httpx.Error(w, 404, "Entry Handle not found by handleId = "+id)
		return nil, false
	}
	return d, true
}

func (s *Service) getHandle(w http.ResponseWriter, r *http.Request) {
	d, ok := s.findHandle(w, r)
	if !ok {
		return
	}
	httpx.Single(w, 200, httpx.Public(d), "/v1/domains/handles/"+str(d["handleId"]))
}

func (s *Service) updateHandle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.findHandle(w, r)
	if !ok {
		return
	}
	var b handleBody
	if err := httpx.Decode(r, &b); err != nil {
		httpx.Error(w, 400, err.Error())
		return
	}
	if m := s.validateHandle(&b, false); m != "" {
		httpx.Error(w, 400, m)
		return
	}
	s.applyHandle(&b, d)
	if err := s.d.Store.Put(collHandles, str(d["handleId"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), "/v1/domains/handles/"+str(d["handleId"]))
}

func (s *Service) setDefaultHandle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.findHandle(w, r)
	if !ok {
		return
	}
	all, err := s.d.Store.List(collHandles)
	if err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	for _, h := range all {
		h["isDefault"] = false
		_ = s.d.Store.Put(collHandles, str(h["handleId"]), h)
	}
	d["isDefault"] = true
	if err := s.d.Store.Put(collHandles, str(d["handleId"]), d); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	httpx.Single(w, 200, httpx.Public(d), "/v1/domains/handles/"+str(d["handleId"]))
}

// deleteHandle is called by the shared DELETE dispatcher.
func (s *Service) deleteHandle(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d, ok := s.handleDoc(w, id)
	if !ok {
		return
	}
	id = str(d["handleId"])
	// Refuse if a domain still points at this handle.
	domains, _ := s.d.Store.List(collDomains)
	for _, dom := range domains {
		if h, ok := dom["handles"].(map[string]any); ok {
			for _, v := range h {
				if str(v) == id {
					httpx.Error(w, 409, "handle "+id+" is used by domain "+str(dom["domain"]))
					return
				}
			}
		}
	}
	if _, err := s.d.Store.Delete(collHandles, id); err != nil {
		httpx.Error(w, 500, err.Error())
		return
	}
	if d["isDefault"] == true {
		if rest, _ := s.d.Store.List(collHandles); len(rest) > 0 {
			rest[0]["isDefault"] = true
			_ = s.d.Store.Put(collHandles, str(rest[0]["handleId"]), rest[0])
		}
	}
	httpx.NoContent(w)
}

func str(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		return strconv.FormatFloat(t, 'f', -1, 64)
	case int64:
		return strconv.FormatInt(t, 10)
	}
	return fmt.Sprint(v)
}
