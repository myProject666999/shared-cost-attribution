package attribution

import (
	"sort"
	"sync"
)

// DailyTenantCost is one tenant's total for a UTC day.
type DailyTenantCost struct {
	Tenant string `json:"tenant"`
	Total  int64  `json:"total"`
}

// DailyReport is one UTC day's costs per tenant.
type DailyReport struct {
	Day         int64             `json:"day"`
	CallCount   int               `json:"call_count"`
	TenantCosts []DailyTenantCost `json:"tenant_costs"`
}

// Ledger is an in-memory ledger keyed by UTC day.  It stores each attributed
// call's tenant breakdown as it was computed, and a daily report simply adds
// those results up tenant by tenant.  Re-aggregating the day's tokens and
// recomputing would round differently, so it is deliberately not done.
type Ledger struct {
	permitMu sync.Mutex
	pending  map[string]struct{} // request ids being recorded right now

	mu      sync.RWMutex
	commits map[string]Result // committed request ids
	byDay   map[int64]map[string]int64
	counts  map[int64]int

	// testHookBeforeReserve and testHookAfterReserve, when set, let tests pin
	// down interleavings: the first runs just before a request id is reserved,
	// the second just after a successful reservation and before the commit.
	// The second is only reached by the submission that won the reservation.
	// testHookMidCommit runs inside the commit lock after each tenant has been
	// added, so a test can hold the ledger half-written and start a concurrent
	// report from another goroutine.
	testHookBeforeReserve func()
	testHookAfterReserve  func()
	testHookMidCommit     func()
}

// NewLedger returns an empty ledger.
func NewLedger() *Ledger {
	return &Ledger{
		pending: make(map[string]struct{}),
		commits: make(map[string]Result),
		byDay:   make(map[int64]map[string]int64),
		counts:  make(map[int64]int),
	}
}

// DayOf returns the UTC day number of a Unix second count.
func DayOf(unix int64) int64 {
	return unix / SecondsPerDay
}

// ErrDuplicateRequest is returned when a request id was already committed or
// is currently being recorded.
type ErrDuplicateRequest struct {
	RequestID string
}

func (e *ErrDuplicateRequest) Error() string {
	return "duplicate request id " + e.RequestID
}

// Record attributes call and adds it to the ledger.
//
// An request id that is already committed returns *ErrDuplicateRequest
// regardless of the new body, so resubmitting a recorded call is always 409.
// Otherwise the call is validated: a *ValidationError touches neither the
// ledger nor the request-id table, so the same id may be submitted again after
// the input is fixed.  A request id whose submission is still in flight also
// returns *ErrDuplicateRequest; the ledger is left unchanged in every failure
// case.
//
// The request id is reserved only after validation, so validation failures
// never consume it, and concurrent submissions of the same id serialise on the
// reservation: exactly one records the call.
func (l *Ledger) Record(call Call) (Result, error) {
	if l.isCommitted(call.RequestID) {
		return Result{}, &ErrDuplicateRequest{RequestID: call.RequestID}
	}
	res, err := Compute(call)
	if err != nil {
		return Result{}, err
	}
	if err := l.reserve(call.RequestID); err != nil {
		return Result{}, err
	}
	defer l.release(call.RequestID)

	if hook := l.testHookAfterReserve; hook != nil {
		hook()
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	day := DayOf(call.Timestamp)
	dayCosts := l.byDay[day]
	if dayCosts == nil {
		dayCosts = make(map[string]int64)
		l.byDay[day] = dayCosts
	}
	// Every tenant of the call is written under the same lock, so a concurrent
	// report sees either the whole breakdown or none of it.  The hook may pause
	// half way through so a test can prove exactly that.
	for i, tc := range res.Tenants {
		dayCosts[tc.Tenant] += tc.Total
		if hook := l.testHookMidCommit; hook != nil && i+1 < len(res.Tenants) {
			hook()
		}
	}
	l.counts[day]++
	l.commits[call.RequestID] = res
	return res, nil
}

func (l *Ledger) isCommitted(id string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	_, ok := l.commits[id]
	return ok
}

func (l *Ledger) reserve(id string) error {
	if hook := l.testHookBeforeReserve; hook != nil {
		hook()
	}
	// The request-id table is guarded by its own mutex; the day data has a
	// separate lock.  A reservation is visible to every other submitter before
	// this call returns, so exactly one of two simultaneous submissions wins.
	l.permitMu.Lock()
	defer l.permitMu.Unlock()
	if _, ok := l.pending[id]; ok {
		return &ErrDuplicateRequest{RequestID: id}
	}
	if l.isCommitted(id) {
		return &ErrDuplicateRequest{RequestID: id}
	}
	l.pending[id] = struct{}{}
	return nil
}

// release is called once the reservation's outcome is visible in commits.
func (l *Ledger) release(id string) {
	l.permitMu.Lock()
	delete(l.pending, id)
	l.permitMu.Unlock()
}

// Get returns the stored result of a committed request id.
func (l *Ledger) Get(requestID string) (Result, bool) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	res, ok := l.commits[requestID]
	return res, ok
}

// Report returns the day's per-tenant totals and the number of calls recorded
// that day, ordered by tenant name.
//
// The read is atomic with respect to Record: a call is either entirely
// present or entirely absent, never a partially written set of tenants.
func (l *Ledger) Report(day int64) DailyReport {
	l.mu.RLock()
	defer l.mu.RUnlock()

	report := DailyReport{
		Day:         day,
		CallCount:   l.counts[day],
		TenantCosts: []DailyTenantCost{},
	}
	costs := l.byDay[day]
	names := make([]string, 0, len(costs))
	for tenant := range costs {
		names = append(names, tenant)
	}
	sort.Strings(names)
	for _, tenant := range names {
		report.TenantCosts = append(report.TenantCosts, DailyTenantCost{
			Tenant: tenant,
			Total:  costs[tenant],
		})
	}
	return report
}
