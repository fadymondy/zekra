package schemacheck

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

// fake drives a Checker with a clock and a catalog read that the test controls (no database).
type fake struct {
	t     time.Time
	fail  bool
	reads int
	res   Result
}

func (f *fake) now() time.Time { return f.t }
func (f *fake) read(context.Context, *sql.DB, []Table) (Result, error) {
	f.reads++
	if f.fail {
		return Result{}, &Error{Stage: "catalog", Kind: "sqlstate", Code: "57P01"}
	}
	return f.res, nil
}
func (f *fake) checker(ttl, stale time.Duration) *Checker {
	return &Checker{TTL: ttl, MaxStale: stale, now: f.now, check: f.read}
}

// The review's case: the last good read is at t0, the catalog then fails persistently. A refresh that
// fails just before MaxStale caches the fallback for a TTL; that cached answer must stop at
// goodAt+MaxStale, not at refresh+TTL.
func TestFallbackIsNotCachedPastMaxStale(t *testing.T) {
	f := &fake{t: time.Unix(1000, 0), res: Result{Checked: 7}}
	c := f.checker(30*time.Second, 2*time.Minute)
	ctx := context.Background()
	if res, err := c.Status(ctx); err != nil || res.Checked != 7 {
		t.Fatalf("first read: %v %+v", err, res)
	}
	f.fail = true
	// 119s after the good read: the refresh fails, the good result (age 119s <= 120s) stands in.
	f.t = f.t.Add(119 * time.Second)
	if res, err := c.Status(ctx); err != nil || res.Checked != 7 {
		t.Fatalf("at 119s the fallback must stand in: %v %+v", err, res)
	}
	reads := f.reads
	// 0.5s later we are still inside the TTL of that failed refresh, and inside MaxStale: cached 200.
	f.t = f.t.Add(500 * time.Millisecond)
	if _, err := c.Status(ctx); err != nil || f.reads != reads {
		t.Fatalf("at 119.5s: err=%v reads %d->%d (cached fallback expected)", err, reads, f.reads)
	}
	// 1s after that: 120.5s since the good read, still inside the failed refresh's 30s TTL. The cached
	// fallback is past MaxStale and must be refused (and the catalog read again).
	f.t = f.t.Add(1 * time.Second)
	if _, err := c.Status(ctx); err == nil {
		t.Fatal("at 120.5s the cached fallback outlived MaxStale: a persistent failure still answered healthy")
	}
	if f.reads != reads+1 {
		t.Fatalf("the expired fallback must trigger a fresh read: reads %d -> %d", reads, f.reads)
	}
}

// Exactly at the limit: age == MaxStale still counts (<=), one tick more does not; the failed answer
// is then cached for the TTL, and a recovery is seen at the next refresh.
func TestFallbackBoundaryAndRecovery(t *testing.T) {
	f := &fake{t: time.Unix(0, 0), res: Result{Checked: 3}}
	c := f.checker(10*time.Second, 60*time.Second)
	ctx := context.Background()
	if _, err := c.Status(ctx); err != nil {
		t.Fatal(err)
	}
	f.fail = true
	f.t = f.t.Add(60 * time.Second) // age == MaxStale
	if _, err := c.Status(ctx); err != nil {
		t.Fatalf("age == MaxStale must still stand in: %v", err)
	}
	f.t = f.t.Add(time.Nanosecond) // the cached fallback's limit (goodAt+MaxStale) was the refresh instant
	if _, err := c.Status(ctx); err == nil {
		t.Fatal("one tick past MaxStale must be an error")
	}
	// the error is cached for the TTL (no read per request against a dead database)...
	reads := f.reads
	f.t = f.t.Add(5 * time.Second)
	if _, err := c.Status(ctx); err == nil || f.reads != reads {
		t.Fatalf("error must be cached for the TTL: err=%v reads %d->%d", err, reads, f.reads)
	}
	// ...and after the TTL a recovered catalog is healthy again.
	f.fail = false
	f.t = f.t.Add(6 * time.Second)
	if res, err := c.Status(ctx); err != nil || res.Checked != 3 {
		t.Fatalf("recovery: %v %+v", err, res)
	}
}

// A good read is reused for the TTL, not longer, and a failure with no good result is an error at once.
func TestGoodReadTTLAndNoFallbackWithoutAGoodRead(t *testing.T) {
	f := &fake{t: time.Unix(0, 0), res: Result{Checked: 1}}
	c := f.checker(30*time.Second, 2*time.Minute)
	ctx := context.Background()
	c.Status(ctx)
	c.Status(ctx)
	if f.reads != 1 {
		t.Fatalf("second call inside the TTL must be cached: %d reads", f.reads)
	}
	f.t = f.t.Add(31 * time.Second)
	c.Status(ctx)
	if f.reads != 2 {
		t.Fatalf("after the TTL a new read is expected: %d reads", f.reads)
	}

	g := &fake{t: time.Unix(0, 0), fail: true}
	d := g.checker(30*time.Second, 2*time.Minute)
	if _, err := d.Status(ctx); err == nil {
		t.Fatal("no good read yet + failure must be an error")
	}
	var ce *Error
	if _, err := d.Status(ctx); !errors.As(err, &ce) {
		t.Fatalf("cached error lost its type: %v", err)
	}
}
