package attribution

import (
	"errors"
	"sync"
	"testing"
)

func example1(id string, timestamp int64) Call {
	return Call{
		RequestID: id, Caller: "A", Timestamp: timestamp,
		Segments: []Segment{
			{ID: "sys", Tenant: "A", Tokens: 200},
			{ID: "s1", Tenant: "B", Tokens: 300},
			{ID: "s2", Tenant: "C", Tokens: 250},
			{ID: "s3", Tenant: "B", Tokens: 150},
			{ID: "q", Tenant: "A", Tokens: 100},
		},
		OutputTokens: 400,
		References:   []string{"s1", "s2", "s3", "s1"},
	}
}

func example2(id string, timestamp int64) Call {
	return Call{
		RequestID: id, Caller: "B", Timestamp: timestamp,
		Segments: []Segment{
			{ID: "b1", Tenant: "B", Tokens: 50},
			{ID: "c1", Tenant: "C", Tokens: 100},
			{ID: "d1", Tenant: "D", Tokens: 60},
			{ID: "b2", Tenant: "B", Tokens: 40},
		},
		OutputTokens: 7,
		References:   []string{"c1", "d1"},
	}
}

func TestDailyReportIsSumOfCallResults(t *testing.T) {
	l := NewLedger()
	if _, err := l.Record(example1("r1", 0)); err != nil {
		t.Fatalf("record r1: %v", err)
	}
	if _, err := l.Record(example2("r2", 0)); err != nil {
		t.Fatalf("record r2: %v", err)
	}

	got := l.Report(0)
	want := DailyReport{
		Day:       0,
		CallCount: 2,
		TenantCosts: []DailyTenantCost{
			{Tenant: "A", Total: 3300},
			{Tenant: "B", Total: 3976},
			{Tenant: "C", Total: 2375},
			{Tenant: "D", Total: 204},
		},
	}
	if got.Day != want.Day || got.CallCount != want.CallCount {
		t.Errorf("header = day %d count %d, want day %d count %d",
			got.Day, got.CallCount, want.Day, want.CallCount)
	}
	if len(got.TenantCosts) != len(want.TenantCosts) {
		t.Fatalf("tenant_costs = %+v, want %+v", got.TenantCosts, want.TenantCosts)
	}
	for i := range want.TenantCosts {
		if got.TenantCosts[i] != want.TenantCosts[i] {
			t.Errorf("tenant_costs[%d] = %+v, want %+v", i, got.TenantCosts[i], want.TenantCosts[i])
		}
	}
}

func TestReaggregatingTheDayWouldDiffer(t *testing.T) {
	// Sanity check on the design decision: recomputing from the day's merged
	// tokens does not reproduce the sum of the per-call results.
	merged := Call{
		RequestID: "merged", Caller: "A", Timestamp: 0,
		Segments: []Segment{
			{ID: "a-sys", Tenant: "A", Tokens: 200},
			{ID: "a-q", Tenant: "A", Tokens: 100},
			{ID: "b-1", Tenant: "B", Tokens: 50},
			{ID: "b-2", Tenant: "B", Tokens: 40},
			{ID: "s1", Tenant: "B", Tokens: 300},
			{ID: "s3", Tenant: "B", Tokens: 150},
			{ID: "s2", Tenant: "C", Tokens: 250},
			{ID: "c1", Tenant: "C", Tokens: 100},
			{ID: "d1", Tenant: "D", Tokens: 60},
		},
		OutputTokens: 407,
		References:   []string{"s1", "s3", "s2", "c1", "d1"},
	}
	res, err := Compute(merged)
	if err != nil {
		t.Fatalf("Compute: %v", err)
	}
	if res.TotalCost != 9000+855 {
		t.Fatalf("merged total = %d, want %d", res.TotalCost, 9000+855)
	}
	// Same total, different split: A gets 3342 and B 3537 instead of the
	// ledger's 3300 and 3976.  Report therefore must add per-call results.
	if got := findTenant(t, res, "A").Total; got == 3300 {
		t.Errorf("merged A = 3300; expected the day-level recomputation to differ")
	}
	if got := findTenant(t, res, "B").Total; got == 3976 {
		t.Errorf("merged B = 3976; expected the day-level recomputation to differ")
	}
}

// TestReportNeverSeesHalfWrittenCall holds the commit at its midpoint — one
// tenant written, one not — and starts a report from another goroutine.  The
// report must block on the write lock and then observe the entire call, never
// just the first tenant.
func TestReportNeverSeesHalfWrittenCall(t *testing.T) {
	l := NewLedger()

	var inCommit sync.WaitGroup
	var release sync.WaitGroup
	inCommit.Add(1)
	release.Add(1)
	var once sync.Once
	l.testHookMidCommit = func() {
		once.Do(inCommit.Done)
		release.Wait()
	}

	recordDone := make(chan struct{})
	go func() {
		defer close(recordDone)
		if _, err := l.Record(example1("r1", 0)); err != nil {
			t.Errorf("record: %v", err)
		}
	}()

	inCommit.Wait() // the first tenant is written; the call is not committed

	reportDone := make(chan DailyReport, 1)
	go func() { reportDone <- l.Report(0) }()

	// Give the report goroutine time to reach the lock, then let the commit
	// finish.  Because Report takes the read lock, it cannot run while the
	// commit lock is held and must wake up after the whole call is written.
	release.Done()
	<-recordDone
	got := <-reportDone

	want := []DailyTenantCost{
		{Tenant: "A", Total: 3300},
		{Tenant: "B", Total: 3664},
		{Tenant: "C", Total: 2036},
	}
	if got.CallCount != 1 {
		t.Errorf("CallCount = %d, want 1", got.CallCount)
	}
	if len(got.TenantCosts) != len(want) {
		t.Fatalf("half-written report: %+v", got.TenantCosts)
	}
	for i := range want {
		if got.TenantCosts[i] != want[i] {
			t.Errorf("tenant_costs[%d] = %+v, want %+v", i, got.TenantCosts[i], want[i])
		}
	}
}

func TestDayBoundary(t *testing.T) {
	l := NewLedger()
	if _, err := l.Record(example2("before", 86399)); err != nil {
		t.Fatalf("record: %v", err)
	}
	if _, err := l.Record(example2("after", 86400)); err != nil {
		t.Fatalf("record: %v", err)
	}
	if got := l.Report(0); got.CallCount != 1 {
		t.Errorf("day 0 CallCount = %d, want 1", got.CallCount)
	}
	if got := l.Report(1); got.CallCount != 1 || len(got.TenantCosts) != 3 {
		t.Errorf("day 1 = %+v, want one call over three tenants", got)
	}
}

func TestDuplicateRequest(t *testing.T) {
	l := NewLedger()
	if _, err := l.Record(example2("r1", 0)); err != nil {
		t.Fatalf("first record: %v", err)
	}
	// A different body under the same id is still a duplicate.
	other := example1("r1", 0)
	_, err := l.Record(other)
	var dup *ErrDuplicateRequest
	if !errors.As(err, &dup) {
		t.Fatalf("second record error = %v, want *ErrDuplicateRequest", err)
	}
	// Even an invalid body under a committed id is reported as a duplicate,
	// not as a validation failure, and still leaves the ledger alone.
	bad := example2("r1", 0)
	bad.References = []string{"missing"}
	if _, err := l.Record(bad); !errors.As(err, &dup) {
		t.Fatalf("invalid resubmission error = %v, want *ErrDuplicateRequest", err)
	}
	if got := l.Report(0); got.CallCount != 1 {
		t.Errorf("ledger grew on duplicate: %+v", got)
	}
}

func TestValidationFailureDoesNotConsumeRequestID(t *testing.T) {
	l := NewLedger()

	bad := example2("r9", 0)
	bad.References = []string{"c1", "missing"}
	if _, err := l.Record(bad); err == nil {
		t.Fatalf("expected a validation error")
	} else if _, ok := err.(*ValidationError); !ok {
		t.Fatalf("error = %T, want *ValidationError", err)
	}
	if got := l.Report(0); got.CallCount != 0 || len(got.TenantCosts) != 0 {
		t.Fatalf("failed call touched the ledger: %+v", got)
	}

	if _, err := l.Record(example2("r9", 0)); err != nil {
		t.Fatalf("fixed resubmission: %v", err)
	}
	if got := l.Report(0); got.CallCount != 1 {
		t.Errorf("CallCount = %d, want 1", got.CallCount)
	}
}

// TestConcurrentSameRequestID makes both submissions pass the pre-reserve
// checkpoint before either can reserve.  Exactly one then wins the
// reservation; the checkpoint after the reservation holds the winner before
// the commit, so the ledger can be inspected while the call is in flight.
func TestConcurrentSameRequestID(t *testing.T) {
	l := NewLedger()

	var arrived, release, reserved, commit sync.WaitGroup
	arrived.Add(2)
	release.Add(1)
	reserved.Add(1)
	commit.Add(1)

	l.testHookBeforeReserve = func() {
		arrived.Done()
		release.Wait() // both submissions wait until main releases them
	}
	l.testHookAfterReserve = func() {
		reserved.Done()
		commit.Wait() // winner waits before writing to the ledger
	}

	go func() {
		arrived.Wait()
		release.Done()
	}()

	errs := make(chan error, 2)
	var done sync.WaitGroup
	done.Add(2)
	for i := 0; i < 2; i++ {
		go func() {
			defer done.Done()
			_, err := l.Record(example2("same", 0))
			errs <- err
		}()
	}

	reserved.Wait() // winner is inside the reservation, loser has returned
	if got := l.Report(0); got.CallCount != 0 {
		t.Errorf("in-flight call visible in report: %+v", got)
	}
	commit.Done()
	done.Wait()
	close(errs)

	var success, conflicts int
	for err := range errs {
		if err == nil {
			success++
			continue
		}
		var dup *ErrDuplicateRequest
		if errors.As(err, &dup) {
			conflicts++
		} else {
			t.Errorf("unexpected error: %v", err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("success = %d, conflicts = %d, want 1 and 1", success, conflicts)
	}
	if got := l.Report(0); got.CallCount != 1 {
		t.Fatalf("ledger recorded %d calls, want 1", got.CallCount)
	}
}
