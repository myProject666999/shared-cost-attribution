package attribution

import (
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"
)

// Handler is the HTTP surface: POST /attribute and GET /report/{day}.
type Handler struct {
	ledger *Ledger
	logger *log.Logger
}

// NewHandler returns a handler over ledger.  If logger is nil, logging is
// discarded.  The handler logs only request ids and per-tenant totals; the
// record never carries prompt text, so there is nothing else to leak.
func NewHandler(ledger *Ledger, logger *log.Logger) *Handler {
	return &Handler{ledger: ledger, logger: logger}
}

// ServeHTTP routes requests.  Paths other than the two documented endpoints
// return 404, and methods other than the documented ones return 405.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case strings.HasPrefix(r.URL.Path, "/report/"):
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.report(w, strings.TrimPrefix(r.URL.Path, "/report/"))
	case r.URL.Path == "/attribute":
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			h.writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		h.attribute(w, r)
	default:
		h.writeError(w, http.StatusNotFound, "not found")
	}
}

func (h *Handler) attribute(w http.ResponseWriter, r *http.Request) {
	var call Call
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&call); err != nil {
		h.writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	// Reject trailing garbage so a mangled body is not silently attributed.
	if dec.More() {
		h.writeError(w, http.StatusBadRequest, "invalid JSON: unexpected data after the object")
		return
	}

	res, err := h.ledger.Record(call)
	if err != nil {
		switch err.(type) {
		case *ValidationError:
			h.writeError(w, http.StatusUnprocessableEntity, err.Error())
		case *ErrDuplicateRequest:
			h.writeError(w, http.StatusConflict, err.Error())
		default:
			h.writeError(w, http.StatusInternalServerError, "internal error")
		}
		return
	}

	h.logf("attribute request_id=%s tenants=%s", res.RequestID, formatTenants(res.Tenants))
	h.writeJSON(w, http.StatusOK, res)
}

func (h *Handler) report(w http.ResponseWriter, raw string) {
	day, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || raw == "" || strings.Contains(raw, "/") {
		h.writeError(w, http.StatusBadRequest, "day must be a signed integer day number")
		return
	}
	report := h.ledger.Report(day)
	h.logf("report day=%d call_count=%d tenants=%s", report.Day, report.CallCount, formatDaily(report.TenantCosts))
	h.writeJSON(w, http.StatusOK, report)
}

func formatTenants(tenants []TenantCost) string {
	var b strings.Builder
	for i, tc := range tenants {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(tc.Tenant)
		b.WriteByte('=')
		b.WriteString(strconv.FormatInt(tc.Total, 10))
	}
	return b.String()
}

func formatDaily(costs []DailyTenantCost) string {
	var b strings.Builder
	for i, c := range costs {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(c.Tenant)
		b.WriteByte('=')
		b.WriteString(strconv.FormatInt(c.Total, 10))
	}
	return b.String()
}

func (h *Handler) logf(format string, args ...any) {
	if h.logger != nil {
		h.logger.Printf(format, args...)
	}
}

func (h *Handler) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func (h *Handler) writeError(w http.ResponseWriter, status int, message string) {
	h.writeJSON(w, status, map[string]string{"error": message})
}
