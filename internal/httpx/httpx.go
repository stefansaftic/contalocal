// Package httpx holds ContaLocal-style response envelopes, errors and pagination.
package httpx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// JSON writes v as a JSON response.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// NoContent writes an empty 204.
func NoContent(w http.ResponseWriter) { w.WriteHeader(http.StatusNoContent) }

// Error writes the error body the real API returns. It is NestJS-style, but
// without an "error" field; validation errors use an array for "message".
func Error(w http.ResponseWriter, status int, msg string) {
	JSON(w, status, map[string]any{
		"statusCode": status,
		"message":    msg,
	})
}

// ErrorMessages writes a validation error whose message is an array, as the
// real API does for query/body validation failures.
func ErrorMessages(w http.ResponseWriter, status int, msgs []string) {
	JSON(w, status, map[string]any{
		"statusCode": status,
		"message":    msgs,
	})
}

// Decode parses the JSON request body into v.
func Decode(r *http.Request, v any) error {
	if r.Body == nil {
		return fmt.Errorf("request body is required")
	}
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		return fmt.Errorf("invalid JSON body: %v", err)
	}
	return nil
}

// Single writes the {data:[...], _links:{self}} envelope used by get/create/update.
func Single(w http.ResponseWriter, status int, data any, self string) {
	JSON(w, status, map[string]any{
		"data":   []any{data},
		"_links": map[string]string{"self": self},
	})
}

// List sorts, paginates and writes the list envelope. items must be JSON objects.
//
// The real API caps size at 100, treats size=0 as the default page size of 10,
// reports 0 pages for an empty result, and always includes all link keys,
// using "" when a link does not apply.
func List(w http.ResponseWriter, r *http.Request, items []map[string]any) {
	q := r.URL.Query()
	size := 10
	if raw := q.Get("size"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			ErrorMessages(w, http.StatusBadRequest, []string{
				"size must not be less than 0",
				"size must be a number conforming to the specified constraints",
			})
			return
		}
		size = n
		if size == 0 {
			size = 10
		}
	}
	if size < 0 {
		ErrorMessages(w, http.StatusBadRequest, []string{"size must not be less than 0"})
		return
	}
	if size > 100 {
		size = 100
	}
	page := 1
	if raw := q.Get("page"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			ErrorMessages(w, http.StatusBadRequest, []string{
				"page must be a number conforming to the specified constraints",
			})
			return
		}
		page = n
	}
	if page < 1 {
		ErrorMessages(w, http.StatusBadRequest, []string{"page must not be less than 1"})
		return
	}
	if ob := q.Get("orderBy"); ob != "" {
		if err := orderBy(items, ob); err != nil {
			ErrorMessages(w, http.StatusBadRequest, []string{err.Error()})
			return
		}
	}
	if items == nil {
		items = []map[string]any{} // encode as [] rather than null
	}
	total := len(items)
	pages := 0
	if size > 0 {
		pages = (total + size - 1) / size
	}
	lo, hi := total, total
	if size > 0 && page-1 <= total/size {
		lo, hi = (page-1)*size, page*size
		if hi > total {
			hi = total
		}
	}
	link := func(p int) string {
		lq := r.URL.Query()
		lq.Set("page", strconv.Itoa(p))
		lq.Set("size", strconv.Itoa(size))
		return r.URL.Path + "?" + lq.Encode()
	}
	first := func() string {
		lq := r.URL.Query()
		lq.Del("page")
		lq.Set("size", strconv.Itoa(size))
		return r.URL.Path + "?" + lq.Encode()
	}
	links := map[string]string{
		"self":     r.URL.Path,
		"first":    first(),
		"previous": "",
		"next":     "",
		"last":     "",
	}
	if page > 1 {
		links["previous"] = link(page - 1)
	}
	if pages > 0 {
		links["last"] = link(pages)
		if page < pages {
			links["next"] = link(page + 1)
		}
	}
	var totalPages any
	if size > 0 {
		totalPages = pages
	}
	JSON(w, http.StatusOK, map[string]any{
		"_pagination": map[string]any{"size": size, "totalElements": total, "totalPages": totalPages, "page": page},
		"data":        items[lo:hi],
		"_links":      links,
	})
}

// orderBy sorts by "field:ASC|DESC" (direction defaults to ASC).
func orderBy(items []map[string]any, spec string) error {
	field, dir, _ := strings.Cut(spec, ":")
	desc := false
	switch strings.ToUpper(dir) {
	case "", "ASC":
	case "DESC":
		desc = true
	default:
		return fmt.Errorf("Order by (%s) invalid format. It should be <field_name>:<asc/desc>", spec)
	}
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i][field], items[j][field]
		var less bool
		switch av := a.(type) {
		case float64:
			bv, _ := b.(float64)
			less = av < bv
		default:
			less = fmt.Sprint(a) < fmt.Sprint(b)
		}
		if desc {
			return !less && fmt.Sprint(a) != fmt.Sprint(b)
		}
		return less
	})
	return nil
}

// Escape path-escapes a value for use in a link.
func Escape(s string) string { return url.PathEscape(s) }

// Public returns a copy of a stored document without internal (underscore-prefixed) fields.
func Public(d map[string]any) map[string]any {
	out := make(map[string]any, len(d))
	for k, v := range d {
		if !strings.HasPrefix(k, "_") {
			out[k] = v
		}
	}
	return out
}
