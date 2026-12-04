package attribution

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func post(t *testing.T, h http.Handler, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
		t.Fatalf("encode body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/attribute", &buf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestHandlerAttribute(t *testing.T) {
	var logs bytes.Buffer
	h := NewHandler(NewLedger(), log.New(&logs, "", 0))

	rec := post(t, h, example1("r1", 0))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var res Result
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if res.RequestID != "r1" || res.Caller != "A" || res.OutputTokens != 400 ||
		len(res.Segments) != 5 || len(res.References) != 4 {
		t.Errorf("call fields not echoed: %+v", res.Call)
	}
	if res.TotalCost != 9000 {
		t.Errorf("total_cost = %d, want 9000", res.TotalCost)
	}
	want := []TenantCost{
		{Tenant: "A", Input: 900, Output: 2400, Total: 3300},
		{Tenant: "B", Input: 1350, Output: 2314, Total: 3664},
		{Tenant: "C", Input: 750, Output: 1286, Total: 2036},
	}
	if len(res.Tenants) != len(want) {
		t.Fatalf("tenants = %+v", res.Tenants)
	}
	for i := range want {
		if res.Tenants[i] != want[i] {
			t.Errorf("tenants[%d] = %+v, want %+v", i, res.Tenants[i], want[i])
		}
	}

	// The log carries the request id and tenant totals only.
	if got := logs.String(); !strings.Contains(got, "request_id=r1") ||
		!strings.Contains(got, "A=3300") || strings.Contains(got, "s1") {
		t.Errorf("unexpected log line: %q", got)
	}
}

func TestHandlerDuplicate(t *testing.T) {
	h := NewHandler(NewLedger(), nil)
	if rec := post(t, h, example2("r1", 0)); rec.Code != http.StatusOK {
		t.Fatalf("first status = %d", rec.Code)
	}
	rec := post(t, h, example2("r1", 0))
	if rec.Code != http.StatusConflict {
		t.Fatalf("second status = %d, want 409", rec.Code)
	}
	report := h.ledger.Report(0)
	if report.CallCount != 1 {
		t.Errorf("call count = %d, want 1", report.CallCount)
	}
}

func TestHandlerValidation(t *testing.T) {
	h := NewHandler(NewLedger(), nil)

	bad := example2("r9", 0)
	bad.References = []string{"c1", "missing"}
	rec := post(t, h, bad)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422: %s", rec.Code, rec.Body)
	}
	if got := h.ledger.Report(0); got.CallCount != 0 {
		t.Fatalf("422 touched the ledger: %+v", got)
	}

	// The same id is free after a validation failure.
	if rec := post(t, h, example2("r9", 0)); rec.Code != http.StatusOK {
		t.Fatalf("retry status = %d, want 200: %s", rec.Code, rec.Body)
	}
	if got := h.ledger.Report(0); got.CallCount != 1 {
		t.Errorf("call count = %d, want 1", got.CallCount)
	}
}

func TestHandlerRejectsMalformedJSON(t *testing.T) {
	h := NewHandler(NewLedger(), nil)
	if rec := post(t, h, "{not json"); rec.Code != http.StatusBadRequest {
		t.Errorf("malformed body status = %d, want 400", rec.Code)
	}
	if rec := post(t, h, "{}"); rec.Code != http.StatusUnprocessableEntity {
		t.Errorf("empty object status = %d, want 422", rec.Code)
	}
}

func TestHandlerReport(t *testing.T) {
	h := NewHandler(NewLedger(), nil)
	post(t, h, example1("r1", 0))
	post(t, h, example2("r2", 0))
	post(t, h, example2("r3", 86400))

	req := httptest.NewRequest(http.MethodGet, "/report/0", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var got DailyReport
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Day != 0 || got.CallCount != 2 {
		t.Errorf("report header = day %d count %d", got.Day, got.CallCount)
	}
	want := []DailyTenantCost{
		{Tenant: "A", Total: 3300},
		{Tenant: "B", Total: 3976},
		{Tenant: "C", Total: 2375},
		{Tenant: "D", Total: 204},
	}
	for i := range want {
		if got.TenantCosts[i] != want[i] {
			t.Errorf("tenant_costs[%d] = %+v, want %+v", i, got.TenantCosts[i], want[i])
		}
	}
}

func TestHandlerRouting(t *testing.T) {
	h := NewHandler(NewLedger(), nil)
	cases := []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/attribute", http.StatusMethodNotAllowed},
		{http.MethodPost, "/report/0", http.StatusMethodNotAllowed},
		{http.MethodGet, "/report/abc", http.StatusBadRequest},
		{http.MethodGet, "/report/-1", http.StatusOK},
		{http.MethodGet, "/elsewhere", http.StatusNotFound},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(c.method, c.path, nil))
		if rec.Code != c.status {
			t.Errorf("%s %s = %d, want %d", c.method, c.path, rec.Code, c.status)
		}
	}
}
