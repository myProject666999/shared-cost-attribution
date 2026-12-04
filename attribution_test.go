package attribution

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func findTenant(t *testing.T, res Result, name string) TenantCost {
	t.Helper()
	for _, tc := range res.Tenants {
		if tc.Tenant == name {
			return tc
		}
	}
	t.Fatalf("tenant %q missing from result %+v", name, res.Tenants)
	return TenantCost{}
}

func TestExamples(t *testing.T) {
	tests := []struct {
		name string
		call Call
		want map[string]TenantCost
		// wantTotal is the call total; wantInput and wantOutput are the
		// per-part totals used to cross-check the sum.
		wantTotal, wantInput, wantOutput int64
	}{
		{
			name: "example 1: repeated reference counts once",
			call: Call{
				RequestID: "r1", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "sys", Tenant: "A", Tokens: 200},
					{ID: "s1", Tenant: "B", Tokens: 300},
					{ID: "s2", Tenant: "C", Tokens: 250},
					{ID: "s3", Tenant: "B", Tokens: 150},
					{ID: "q", Tenant: "A", Tokens: 100},
				},
				OutputTokens: 400,
				References:   []string{"s1", "s2", "s3", "s1"},
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 900, Output: 2400, Total: 3300},
				"B": {Tenant: "B", Input: 1350, Output: 2314, Total: 3664},
				"C": {Tenant: "C", Input: 750, Output: 1286, Total: 2036},
			},
			wantTotal: 9000, wantInput: 3000, wantOutput: 6000,
		},
		{
			name: "example 2: larger fraction wins the extra point",
			call: Call{
				RequestID: "r2", Caller: "B", Timestamp: 0,
				Segments: []Segment{
					{ID: "b1", Tenant: "B", Tokens: 50},
					{ID: "c1", Tenant: "C", Tokens: 100},
					{ID: "d1", Tenant: "D", Tokens: 60},
					{ID: "b2", Tenant: "B", Tokens: 40},
				},
				OutputTokens: 7,
				References:   []string{"c1", "d1"},
			},
			want: map[string]TenantCost{
				"B": {Tenant: "B", Input: 270, Output: 42, Total: 312},
				"C": {Tenant: "C", Input: 300, Output: 39, Total: 339},
				"D": {Tenant: "D", Input: 180, Output: 24, Total: 204},
			},
			wantTotal: 855, wantInput: 750, wantOutput: 105,
		},
		{
			name: "example 3: zero output tokens, caller still listed",
			call: Call{
				RequestID: "r3", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "a1", Tenant: "A", Tokens: 100},
					{ID: "c1", Tenant: "C", Tokens: 100},
				},
				OutputTokens: 0,
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 300, Total: 300},
				"C": {Tenant: "C", Input: 300, Total: 300},
			},
			wantTotal: 600, wantInput: 600, wantOutput: 0,
		},
		{
			name: "example 4: no references leaves the remainder with the caller",
			call: Call{
				RequestID: "r4", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "a1", Tenant: "A", Tokens: 100},
					{ID: "c1", Tenant: "C", Tokens: 100},
				},
				OutputTokens: 11,
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 300, Output: 165, Total: 465},
				"C": {Tenant: "C", Input: 300, Total: 300},
			},
			wantTotal: 765, wantInput: 600, wantOutput: 165,
		},
		{
			name: "example 5: caller's own segment earns output weight",
			call: Call{
				RequestID: "r5", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "a1", Tenant: "A", Tokens: 100},
					{ID: "b1", Tenant: "B", Tokens: 100},
				},
				OutputTokens: 10,
				References:   []string{"a1", "b1"},
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 300, Output: 105, Total: 405},
				"B": {Tenant: "B", Input: 300, Output: 45, Total: 345},
			},
			wantTotal: 750, wantInput: 600, wantOutput: 150,
		},
		{
			name: "example 6: tied fractions broken by tenant name",
			call: Call{
				RequestID: "r6", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "a1", Tenant: "A", Tokens: 10},
					{ID: "b1", Tenant: "B", Tokens: 10},
					{ID: "c1", Tenant: "C", Tokens: 10},
				},
				OutputTokens: 1,
				References:   []string{"b1", "c1"},
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 30, Output: 6, Total: 36},
				"B": {Tenant: "B", Input: 30, Output: 5, Total: 35},
				"C": {Tenant: "C", Input: 30, Output: 4, Total: 34},
			},
			wantTotal: 105, wantInput: 90, wantOutput: 15,
		},
		{
			name: "example 7: large numbers do not wrap",
			call: Call{
				RequestID: "r7", Caller: "A", Timestamp: 0,
				Segments: []Segment{
					{ID: "a1", Tenant: "A", Tokens: 4_000_000_000},
					{ID: "b1", Tenant: "B", Tokens: 3_000_000_000},
					{ID: "c1", Tenant: "C", Tokens: 7_000_000_001},
				},
				OutputTokens: 3_000_000_007,
				References:   []string{"b1", "c1"},
			},
			want: map[string]TenantCost{
				"A": {Tenant: "A", Input: 12_000_000_000, Output: 18_000_000_042, Total: 30_000_000_042},
				"B": {Tenant: "B", Input: 9_000_000_000, Output: 8_100_000_018, Total: 17_100_000_018},
				"C": {Tenant: "C", Input: 21_000_000_003, Output: 18_900_000_045, Total: 39_900_000_048},
			},
			wantTotal: 87_000_000_108, wantInput: 42_000_000_003, wantOutput: 45_000_000_105,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := Compute(tt.call)
			if err != nil {
				t.Fatalf("Compute: %v", err)
			}
			if res.TotalCost != tt.wantTotal {
				t.Errorf("TotalCost = %d, want %d", res.TotalCost, tt.wantTotal)
			}
			if len(res.Tenants) != len(tt.want) {
				t.Fatalf("got %d tenants, want %d: %+v", len(res.Tenants), len(tt.want), res.Tenants)
			}
			var sum int64
			var sumIn, sumOut int64
			for _, tc := range res.Tenants {
				w, ok := tt.want[tc.Tenant]
				if !ok {
					t.Fatalf("unexpected tenant %q", tc.Tenant)
				}
				if tc != w {
					t.Errorf("tenant %q = %+v, want %+v", tc.Tenant, tc, w)
				}
				sum += tc.Total
				sumIn += tc.Input
				sumOut += tc.Output
			}
			if sum != tt.wantTotal {
				t.Errorf("tenant totals sum to %d, want %d", sum, tt.wantTotal)
			}
			if sumIn != tt.wantInput {
				t.Errorf("input parts sum to %d, want %d", sumIn, tt.wantInput)
			}
			if sumOut != tt.wantOutput {
				t.Errorf("output parts sum to %d, want %d", sumOut, tt.wantOutput)
			}
			// Tenants are listed in lexicographic order.
			for i := 1; i < len(res.Tenants); i++ {
				if res.Tenants[i-1].Tenant > res.Tenants[i].Tenant {
					t.Errorf("tenants not sorted: %+v", res.Tenants)
				}
			}
		})
	}
}

func TestCallerListedEvenWhenZero(t *testing.T) {
	// The caller owns no segment and nothing is referenced: the caller still
	// appears with a zero breakdown.
	call := Call{
		RequestID: "zero-caller", Caller: "A",
		Segments:     []Segment{{ID: "b1", Tenant: "B", Tokens: 10}},
		OutputTokens: 0,
	}
	res, err := Compute(call)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	a := findTenant(t, res, "A")
	if a != (TenantCost{Tenant: "A"}) {
		t.Errorf("caller entry = %+v, want zero", a)
	}
	if got := findTenant(t, res, "B"); got.Total != 30 {
		t.Errorf("B total = %d, want 30", got.Total)
	}
}

func TestMissingReferencesEqualsEmpty(t *testing.T) {
	base := Call{
		RequestID: "x", Caller: "A",
		Segments:     []Segment{{ID: "a1", Tenant: "A", Tokens: 100}, {ID: "b1", Tenant: "B", Tokens: 100}},
		OutputTokens: 11,
	}
	withNil := base
	withNil.References = nil
	withEmpty := base
	withEmpty.References = []string{}

	r1, err := Compute(withNil)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	r2, err := Compute(withEmpty)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if !reflect.DeepEqual(r1.Tenants, r2.Tenants) || r1.TotalCost != r2.TotalCost {
		t.Errorf("nil and empty references differ: %+v vs %+v", r1.Tenants, r2.Tenants)
	}

	// The echo uses the same normal form: an empty array, never null.
	b1, _ := json.Marshal(r1)
	b2, _ := json.Marshal(r2)
	if !bytes.Equal(b1, b2) {
		t.Errorf("nil and empty references serialise differently:\n%s\n%s", b1, b2)
	}
}

func TestValidation(t *testing.T) {
	valid := Call{
		RequestID: "v", Caller: "A",
		Segments:     []Segment{{ID: "s1", Tenant: "A", Tokens: 10}},
		OutputTokens: 10,
	}
	cases := []struct {
		name   string
		mutate func(*Call)
	}{
		{"empty caller", func(c *Call) { c.Caller = "" }},
		{"negative output", func(c *Call) { c.OutputTokens = -1 }},
		{"empty segment tenant", func(c *Call) { c.Segments[0].Tenant = "" }},
		{"zero segment tokens", func(c *Call) { c.Segments[0].Tokens = 0 }},
		{"negative segment tokens", func(c *Call) { c.Segments[0].Tokens = -5 }},
		{"duplicate segment id", func(c *Call) {
			c.Segments = append(c.Segments, Segment{ID: "s1", Tenant: "B", Tokens: 5})
		}},
		{"unknown reference", func(c *Call) { c.References = []string{"nope"} }},
		{"no segments", func(c *Call) { c.Segments = nil }},
		{"output over limit", func(c *Call) { c.OutputTokens = MaxTokens + 1 }},
		{"segment tokens over limit", func(c *Call) { c.Segments[0].Tokens = MaxTokens + 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := valid
			c.Segments = []Segment{{ID: "s1", Tenant: "A", Tokens: 10}}
			tc.mutate(&c)
			_, err := Compute(c)
			if err == nil {
				t.Fatalf("expected a validation error")
			}
			if _, ok := err.(*ValidationError); !ok {
				t.Fatalf("error is %T, want *ValidationError", err)
			}
		})
	}
}

func TestMaxTokensAccepted(t *testing.T) {
	// The boundary itself is allowed.
	call := Call{
		RequestID: "max", Caller: "A",
		Segments:     []Segment{{ID: "s1", Tenant: "A", Tokens: MaxTokens}},
		OutputTokens: MaxTokens,
	}
	if _, err := Compute(call); err != nil {
		t.Fatalf("Compute at the boundary: %v", err)
	}
}
