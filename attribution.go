// Package attribution implements per-tenant cost attribution for a single
// model call, an in-memory daily ledger, and an HTTP handler for both.
//
// Prices are expressed in cost points, the smallest unit of the ledger:
// input costs 3 points per prompt token and output costs 15 points per
// generated token.  All attribution arithmetic is exact; no point is lost or
// invented when the call is split between tenants.
package attribution

import (
	"fmt"
	"math/big"
	"sort"
)

const (
	// InputPricePerToken is the price of one prompt token, in cost points.
	InputPricePerToken int64 = 3
	// OutputPricePerToken is the price of one generated token, in cost points.
	OutputPricePerToken int64 = 15
	// CallerOutputSharePercent is the share of the output cost that the caller
	// bears before the remainder is shared with the owners of referenced
	// segments.
	CallerOutputSharePercent int64 = 40
	// MaxTokens is the largest allowed token count for the output or for one
	// single prompt segment (one hundred 亿, i.e. 10^10).
	MaxTokens int64 = 10_000_000_000
	// SecondsPerDay is the number of Unix seconds in one UTC day.
	SecondsPerDay int64 = 86_400
)

// Segment is one prompt fragment.  Callers' own system prompt and question
// are represented as segments owned by the caller.  Segment never carries the
// prompt text, so neither responses nor ledger snapshots can expose it.
type Segment struct {
	ID     string `json:"id"`
	Tenant string `json:"tenant"`
	Tokens int64  `json:"tokens"`
}

// Call is the record of one model call.
//
// References may repeat an id; a missing "references" field and an empty
// array mean the same thing.  Timestamp is a Unix time in seconds; its UTC
// day is Timestamp divided by 86400.
type Call struct {
	RequestID    string    `json:"request_id"`
	Caller       string    `json:"caller"`
	Timestamp    int64     `json:"timestamp"`
	Segments     []Segment `json:"segments"`
	OutputTokens int64     `json:"output_tokens"`
	References   []string  `json:"references"`
}

// TenantCost is one tenant's slice of a call.  Input and Output are in cost
// points; Total is their sum.
type TenantCost struct {
	Tenant string `json:"tenant"`
	Input  int64  `json:"input"`
	Output int64  `json:"output"`
	Total  int64  `json:"total"`
}

// Result is the attributed call.  The call's own fields are echoed back (never
// any prompt text), followed by the per-tenant breakdown and the call total.
// A "references" field that was omitted is echoed as an empty array, since the
// rules treat the two as equivalent.
type Result struct {
	Call
	Tenants   []TenantCost `json:"tenants"`
	TotalCost int64        `json:"total_cost"`
}

// ValidationError reports a call that cannot be attributed.  It maps to HTTP
// 422 and never consumes the request id.
type ValidationError struct {
	Field  string
	Reason string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return e.Reason
	}
	return e.Field + ": " + e.Reason
}

func invalid(field, format string, args ...any) error {
	return &ValidationError{Field: field, Reason: fmt.Sprintf(format, args...)}
}

// validate checks every 422 condition and returns the segment lookup table and
// the total prompt token count.
func (c *Call) validate() (map[string]Segment, int64, error) {
	if c.Caller == "" {
		return nil, 0, invalid("caller", "must not be empty")
	}
	if c.OutputTokens < 0 {
		return nil, 0, invalid("output_tokens", "must not be negative")
	}
	if c.OutputTokens > MaxTokens {
		return nil, 0, invalid("output_tokens", "must not exceed %d", MaxTokens)
	}
	if len(c.Segments) == 0 {
		return nil, 0, invalid("segments", "total prompt tokens is zero")
	}

	byID := make(map[string]Segment, len(c.Segments))
	var total int64
	for i, s := range c.Segments {
		field := fmt.Sprintf("segments[%d]", i)
		if s.Tenant == "" {
			return nil, 0, invalid(field+".tenant", "must not be empty")
		}
		if s.Tokens <= 0 {
			return nil, 0, invalid(field+".tokens", "must be greater than zero")
		}
		if s.Tokens > MaxTokens {
			return nil, 0, invalid(field+".tokens", "must not exceed %d", MaxTokens)
		}
		if _, dup := byID[s.ID]; dup {
			return nil, 0, invalid(field+".id", "duplicate segment id %q", s.ID)
		}
		byID[s.ID] = s
		total += s.Tokens
	}
	if total == 0 {
		return nil, 0, invalid("segments", "total prompt tokens is zero")
	}

	for i, id := range c.References {
		if _, ok := byID[id]; !ok {
			return nil, 0, invalid(fmt.Sprintf("references[%d]", i), "unknown segment id %q", id)
		}
	}
	return byID, total, nil
}

// Compute attributes one call without touching any ledger.  It returns a
// *ValidationError for every 422 condition.
func Compute(call Call) (Result, error) {
	// Work on a normalized copy: a missing reference list behaves like an empty
	// one, and the echoed call shows an empty array rather than null.  The
	// segment list is normalised the same way.  The slice headers are copied by
	// value, so the caller's slices are never mutated.
	work := call
	if work.References == nil {
		work.References = []string{}
	}
	if work.Segments == nil {
		work.Segments = []Segment{}
	}

	byID, totalTokens, err := work.validate()
	if err != nil {
		return Result{}, err
	}

	// Input: each tenant owns the sum of its segments' tokens.  Merging the
	// segments of one tenant before sharing is what makes the split exact:
	// tenant_input = tenant_tokens * 3.
	tenantTokens := make(map[string]int64, len(byID))
	for _, s := range work.Segments {
		tenantTokens[s.Tenant] += s.Tokens
	}
	inputTotal := totalTokens * InputPricePerToken
	inputByTenant := make(map[string]int64, len(tenantTokens))
	for tenant, tokens := range tenantTokens {
		inputByTenant[tenant] = tokens * InputPricePerToken
	}

	// Output: the caller bears a floored 40% base share; the remainder follows
	// the owners of the distinct referenced segments, weighted by their token
	// counts.  Each referenced segment counts once no matter how often it is
	// cited.
	outputTotal := work.OutputTokens * OutputPricePerToken
	callerBase := outputTotal * CallerOutputSharePercent / 100
	remainder := outputTotal - callerBase

	outputByTenant := map[string]int64{work.Caller: callerBase}

	referenced := make(map[string]struct{}, len(work.References))
	for _, id := range work.References {
		referenced[id] = struct{}{}
	}

	if remainder != 0 {
		if len(referenced) == 0 {
			// Nothing was cited: the whole remainder stays with the caller.
			outputByTenant[work.Caller] += remainder
		} else {
			weights := make(map[string]int64, len(referenced))
			for id := range referenced {
				s := byID[id]
				weights[s.Tenant] += s.Tokens
			}
			for tenant, share := range allocate(remainder, weights) {
				outputByTenant[tenant] += share
			}
		}
	}

	// Every owner of a segment appears, and the caller appears even when it
	// owns nothing and owes nothing.
	seen := make(map[string]struct{}, len(tenantTokens)+len(outputByTenant)+1)
	seen[work.Caller] = struct{}{}
	for tenant := range tenantTokens {
		seen[tenant] = struct{}{}
	}
	for tenant := range outputByTenant {
		seen[tenant] = struct{}{}
	}
	names := make([]string, 0, len(seen))
	for tenant := range seen {
		names = append(names, tenant)
	}
	sort.Strings(names)

	tenants := make([]TenantCost, 0, len(names))
	for _, tenant := range names {
		tc := TenantCost{
			Tenant: tenant,
			Input:  inputByTenant[tenant],
			Output: outputByTenant[tenant],
		}
		tc.Total = tc.Input + tc.Output
		tenants = append(tenants, tc)
	}

	return Result{
		Call:      work,
		Tenants:   tenants,
		TotalCost: inputTotal + outputTotal,
	}, nil
}

// allocate splits amount over tenants in proportion to weights using the
// largest-remainder method.  Every tenant first receives the integer part of
// its exact share; the leftover points are handed out one at a time, largest
// fractional part first, ties broken by tenant name in lexicographic order.
// The returned shares always sum to amount.
//
// The numerator amount*weight can exceed 64 bits, so the arithmetic is done
// with math/big; no intermediate value is allowed to wrap.
func allocate(amount int64, weights map[string]int64) map[string]int64 {
	out := make(map[string]int64, len(weights))
	if amount == 0 || len(weights) == 0 {
		return out
	}

	// totalWeight is the sum of all positive weights and therefore non-zero.
	totalWeight := new(big.Int)
	for _, w := range weights {
		totalWeight.Add(totalWeight, big.NewInt(w))
	}
	amountBig := big.NewInt(amount)

	type part struct {
		tenant   string
		floor    *big.Int
		fraction *big.Int // exact residue: amount*weight mod totalWeight
	}
	parts := make([]part, 0, len(weights))
	sumFloor := new(big.Int)

	for tenant, weight := range weights {
		numerator := new(big.Int).Mul(amountBig, big.NewInt(weight))
		q := new(big.Int)
		r := new(big.Int)
		q.QuoRem(numerator, totalWeight, r)
		parts = append(parts, part{tenant: tenant, floor: q, fraction: r})
		sumFloor.Add(sumFloor, q)
	}

	// leftover is the number of points still unassigned.  Because each
	// fractional part is strictly below one, leftover < len(parts).
	leftover := new(big.Int).Sub(amountBig, sumFloor).Int64()

	sort.Slice(parts, func(i, j int) bool {
		if c := parts[i].fraction.Cmp(parts[j].fraction); c != 0 {
			return c > 0
		}
		return parts[i].tenant < parts[j].tenant
	})
	for i := int64(0); i < leftover && i < int64(len(parts)); i++ {
		parts[i].floor.Add(parts[i].floor, big.NewInt(1))
	}

	for _, p := range parts {
		out[p.tenant] = p.floor.Int64()
	}
	return out
}
