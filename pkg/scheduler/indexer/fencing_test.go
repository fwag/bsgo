package indexer_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openSUSE/bsgo/pkg/scheduler/buildrepo"
	"github.com/openSUSE/bsgo/pkg/scheduler/coord"
	"github.com/openSUSE/bsgo/pkg/scheduler/indexer"
)

// hookBlobs runs hook once, just before the first index entries object is
// written, and counts the entries objects written.
type hookBlobs struct {
	buildrepo.Blobs
	mu      sync.Mutex
	hook    func()
	entries int
}

func (h *hookBlobs) PutObject(ctx context.Context, key string, data []byte) error {
	if strings.Contains(key, "entries") {
		h.mu.Lock()
		h.entries++
		hook := h.hook
		h.hook = nil
		h.mu.Unlock()
		if hook != nil {
			hook()
		}
	}
	return h.Blobs.PutObject(ctx, key, data)
}

func (h *hookBlobs) written() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.entries
}

// clock is a controllable time source for the lease store.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// raceEnv is an env with a slow writer (blobs wrapped by a hook) and a second
// writer on the same store, blobs and lease coordinator.
type raceEnv struct {
	*env
	slow  *indexer.Indexer
	hb    *hookBlobs
	clock *clock
}

func newRaceEnv(t *testing.T) *raceEnv {
	e := newEnv(t)
	clk := &clock{t: time.Unix(1_000_000, 0)}
	leases := &coord.Memory{Now: clk.now, TTL: 30 * time.Second}
	e.ix.Leases, e.ix.Owner = leases, "fast"
	hb := &hookBlobs{Blobs: e.blobs}
	slow := *e.ix
	slow.Blobs, slow.Owner = hb, "slow"
	slow.RenewEvery = time.Hour // the lease is never renewed: it expires mid-write
	return &raceEnv{env: e, slow: &slow, hb: hb, clock: clk}
}

// expireAnd makes the slow writer's lease expire and then runs fn, as another
// writer would.
func (r *raceEnv) expireAnd(fn func()) {
	r.hb.hook = func() {
		r.clock.advance(time.Minute)
		fn()
	}
}

func TestLeaseExpiringMidWriteLosesNoUnit(t *testing.T) {
	r := newRaceEnv(t)
	arts := r.upload("a", rpm("a", "1"))
	r.expireAnd(func() {
		if _, err := r.integrate("b", r.upload("b", rpm("b", "1"))); err != nil {
			t.Error(err)
		}
	})
	changed, err := r.slow.Integrate(context.Background(), indexer.Finished{Prpa: r.prpa, Unit: "a", Artifacts: arts})
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	got := r.names()
	slices.Sort(got)
	if want := []string{"a:a-1-1.x86_64.rpm", "b:b-1-1.x86_64.rpm"}; !slices.Equal(got, want) {
		t.Errorf("index %v, want %v: the second writer's unit was overwritten", got, want)
	}
	if n := r.hb.written(); n != 2 {
		t.Errorf("slow writer wrote %d entries objects, want 2 (the swap mismatch recomputes once)", n)
	}
}

func TestSwapMismatchIsBoundedByRetries(t *testing.T) {
	r := newRaceEnv(t)
	arts := r.upload("a", rpm("a", "1"))
	round := 0
	var hook func()
	hook = func() {
		round++
		r.clock.advance(time.Minute)
		if _, err := r.integrate("b", r.upload("b", rpm("b", string(rune('0'+round))))); err != nil {
			t.Error(err)
		}
		r.hb.mu.Lock()
		r.hb.hook = hook
		r.hb.mu.Unlock()
	}
	r.hb.hook = hook
	_, err := r.slow.Integrate(context.Background(), indexer.Finished{Prpa: r.prpa, Unit: "a", Artifacts: arts})
	if err == nil || !strings.Contains(err.Error(), "keeps changing") {
		t.Fatalf("got %v, want an error after the bounded retries", err)
	}
	if n := r.hb.written(); n != 5 {
		t.Errorf("%d attempts, want 5", n)
	}
}

func TestRebuildRacingIntegrateKeepsIntegratedUnit(t *testing.T) {
	r := newRaceEnv(t)
	r.upload("a", rpm("a", "1"))
	units := indexer.UnitsFromKeys(r.prpa, r.blobs.Keys())
	r.expireAnd(func() {
		if _, err := r.integrate("b", r.upload("b", rpm("b", "1"))); err != nil {
			t.Error(err)
		}
	})
	res, err := r.slow.Rebuild(context.Background(), r.prpa, units, false)
	if err != nil || !res.Changed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	got := r.names()
	slices.Sort(got)
	if want := []string{"a:a-1-1.x86_64.rpm", "b:b-1-1.x86_64.rpm"}; !slices.Equal(got, want) {
		t.Errorf("index %v, want %v: the rebuild overwrote the integration", got, want)
	}
}

func TestLeaseIsRenewedWhileWriting(t *testing.T) {
	r := newRaceEnv(t)
	r.slow.RenewEvery = time.Millisecond
	arts := r.upload("a", rpm("a", "1"))
	var other error
	r.hb.hook = func() {
		// Outlive several TTLs of the slow writer: renewals must keep the
		// lease, so a competing writer cannot take it in between.
		for range 5 {
			time.Sleep(5 * time.Millisecond)
			r.clock.advance(20 * time.Second)
		}
		_, other = r.fast().TryLease(context.Background(), "index/"+r.prpa.String(), "intruder")
	}
	if _, err := r.slow.Integrate(context.Background(), indexer.Finished{Prpa: r.prpa, Unit: "a", Artifacts: arts}); err != nil {
		t.Fatal(err)
	}
	if other == nil {
		t.Error("an intruder took the lease although the writer was renewing it")
	}
}

func (r *raceEnv) fast() coord.Coordinator { return r.ix.Leases }
