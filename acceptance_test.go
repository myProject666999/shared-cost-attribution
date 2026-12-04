package attribution

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newServer(t *testing.T) (*httptest.Server, *Ledger) {
	t.Helper()
	l := NewLedger()
	srv := httptest.NewServer(NewHandler(l, nil))
	t.Cleanup(srv.Close)
	return srv, l
}

func postJSON(t *testing.T, url string, body string) (*http.Response, []byte) {
	t.Helper()
	resp, err := http.Post(url+"/attribute", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp, buf.Bytes()
}

// TestAcceptanceOverHTTP walks the worked examples through the real handler.
func TestAcceptanceOverHTTP(t *testing.T) {
	srv, ledger := newServer(t)

	cases := []struct {
		body   string
		totals map[string]int64
		total  int64
	}{
		{ // 例一
			body: `{"request_id":"e1","caller":"A","timestamp":0,
			 "segments":[{"id":"sys","tenant":"A","tokens":200},{"id":"s1","tenant":"B","tokens":300},
			 {"id":"s2","tenant":"C","tokens":250},{"id":"s3","tenant":"B","tokens":150},
			 {"id":"q","tenant":"A","tokens":100}],
			 "output_tokens":400,"references":["s1","s2","s3","s1"]}`,
			totals: map[string]int64{"A": 3300, "B": 3664, "C": 2036}, total: 9000,
		},
		{ // 例二
			body: `{"request_id":"e2","caller":"B","timestamp":0,
			 "segments":[{"id":"b1","tenant":"B","tokens":50},{"id":"c1","tenant":"C","tokens":100},
			 {"id":"d1","tenant":"D","tokens":60},{"id":"b2","tenant":"B","tokens":40}],
			 "output_tokens":7,"references":["c1","d1"]}`,
			totals: map[string]int64{"B": 312, "C": 339, "D": 204}, total: 855,
		},
		{ // 例三
			body: `{"request_id":"e3","caller":"A","timestamp":0,
			 "segments":[{"id":"a1","tenant":"A","tokens":100},{"id":"c1","tenant":"C","tokens":100}],
			 "output_tokens":0,"references":[]}`,
			totals: map[string]int64{"A": 300, "C": 300}, total: 600,
		},
		{ // 例四, references omitted entirely
			body: `{"request_id":"e4","caller":"A","timestamp":0,
			 "segments":[{"id":"a1","tenant":"A","tokens":100},{"id":"c1","tenant":"C","tokens":100}],
			 "output_tokens":11}`,
			totals: map[string]int64{"A": 465, "C": 300}, total: 765,
		},
		{ // 例五
			body: `{"request_id":"e5","caller":"A","timestamp":0,
			 "segments":[{"id":"a1","tenant":"A","tokens":100},{"id":"b1","tenant":"B","tokens":100}],
			 "output_tokens":10,"references":["a1","b1"]}`,
			totals: map[string]int64{"A": 405, "B": 345}, total: 750,
		},
		{ // 例六
			body: `{"request_id":"e6","caller":"A","timestamp":0,
			 "segments":[{"id":"a1","tenant":"A","tokens":10},{"id":"b1","tenant":"B","tokens":10},
			 {"id":"c1","tenant":"C","tokens":10}],
			 "output_tokens":1,"references":["b1","c1"]}`,
			totals: map[string]int64{"A": 36, "B": 35, "C": 34}, total: 105,
		},
		{ // 例七
			body: `{"request_id":"e7","caller":"A","timestamp":0,
			 "segments":[{"id":"a1","tenant":"A","tokens":4000000000},{"id":"b1","tenant":"B","tokens":3000000000},
			 {"id":"c1","tenant":"C","tokens":7000000001}],
			 "output_tokens":3000000007,"references":["b1","c1"]}`,
			totals: map[string]int64{
				"A": 30_000_000_042, "B": 17_100_000_018, "C": 39_900_000_048,
			}, total: 87_000_000_108,
		},
	}

	for i, tc := range cases {
		resp, body := postJSON(t, srv.URL, tc.body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("case %d: status %d: %s", i, resp.StatusCode, body)
		}
		var res Result
		if err := json.Unmarshal(body, &res); err != nil {
			t.Fatalf("case %d: decode: %v", i, err)
		}
		if res.TotalCost != tc.total {
			t.Errorf("case %d: total_cost = %d, want %d", i, res.TotalCost, tc.total)
		}
		if len(res.Tenants) != len(tc.totals) {
			t.Fatalf("case %d: tenants = %+v", i, res.Tenants)
		}
		var sum int64
		for j, got := range res.Tenants {
			if j > 0 && res.Tenants[j-1].Tenant >= got.Tenant {
				t.Errorf("case %d: tenants not sorted: %+v", i, res.Tenants)
			}
			if want, ok := tc.totals[got.Tenant]; !ok || got.Total != want {
				t.Errorf("case %d: tenant %q total = %d, want %d", i, got.Tenant, got.Total, want)
			}
			sum += got.Total
		}
		if sum != tc.total {
			t.Errorf("case %d: tenant totals sum to %d, call total %d", i, sum, tc.total)
		}
	}

	if got := ledger.Report(0); got.CallCount != 7 {
		t.Errorf("call count = %d, want 7 (examples 1-7 all on day 0)", got.CallCount)
	}
}

func TestAcceptanceReportIsolated(t *testing.T) {
	// Examples 1 and 2 alone, to check the documented daily report exactly.
	srv, ledger := newServer(t)
	postJSON(t, srv.URL, `{"request_id":"e1","caller":"A","timestamp":0,
	 "segments":[{"id":"sys","tenant":"A","tokens":200},{"id":"s1","tenant":"B","tokens":300},
	 {"id":"s2","tenant":"C","tokens":250},{"id":"s3","tenant":"B","tokens":150},
	 {"id":"q","tenant":"A","tokens":100}],
	 "output_tokens":400,"references":["s1","s2","s3","s1"]}`)
	postJSON(t, srv.URL, `{"request_id":"e2","caller":"B","timestamp":0,
	 "segments":[{"id":"b1","tenant":"B","tokens":50},{"id":"c1","tenant":"C","tokens":100},
	 {"id":"d1","tenant":"D","tokens":60},{"id":"b2","tenant":"B","tokens":40}],
	 "output_tokens":7,"references":["c1","d1"]}`)

	report := ledger.Report(0)
	want := []DailyTenantCost{
		{Tenant: "A", Total: 3300}, {Tenant: "B", Total: 3976},
		{Tenant: "C", Total: 2375}, {Tenant: "D", Total: 204},
	}
	if report.CallCount != 2 {
		t.Errorf("call count = %d, want 2", report.CallCount)
	}
	if len(report.TenantCosts) != len(want) {
		t.Fatalf("tenant_costs = %+v", report.TenantCosts)
	}
	for i := range want {
		if report.TenantCosts[i] != want[i] {
			t.Errorf("tenant_costs[%d] = %+v, want %+v", i, report.TenantCosts[i], want[i])
		}
	}
}

func TestAcceptanceRetryWithSameID(t *testing.T) {
	srv, ledger := newServer(t)

	bad := `{"request_id":"r9","caller":"A","timestamp":0,
	 "segments":[{"id":"a1","tenant":"A","tokens":10},{"id":"b1","tenant":"B","tokens":10}],
	 "output_tokens":1,"references":["missing"]}`
	resp, body := postJSON(t, srv.URL, bad)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad submission status = %d: %s", resp.StatusCode, body)
	}
	if got := ledger.Report(0); got.CallCount != 0 {
		t.Fatalf("422 recorded a call: %+v", got)
	}

	good := `{"request_id":"r9","caller":"A","timestamp":0,
	 "segments":[{"id":"a1","tenant":"A","tokens":10},{"id":"b1","tenant":"B","tokens":10}],
	 "output_tokens":1,"references":["b1"]}`
	resp, body = postJSON(t, srv.URL, good)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("retry status = %d: %s", resp.StatusCode, body)
	}
	if got := ledger.Report(0); got.CallCount != 1 {
		t.Errorf("call count = %d, want 1", got.CallCount)
	}
}
