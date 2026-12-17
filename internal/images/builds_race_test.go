package images

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/managedimages"
	"github.com/intentius/m80/internal/store"
)

// newRealHarness is newHarness on the wall clock. The fake clock runs every
// timer on the goroutine that calls Advance, which is the test goroutine, so
// a build timer and a handler can never overlap and -race has nothing to
// see. The shipped binary runs timers on their own goroutines; this does too.
func newRealHarness(t *testing.T, delay time.Duration) *harness {
	t.Helper()
	st := store.New()
	srv := api.NewServer(clock.Real{}, st, "test")
	managedimages.Register(srv)
	svc := NewService(clock.Real{}, st, delay)
	Register(srv, svc, nil)
	return &harness{srv: srv, svc: svc}
}

// Build timers wrote version, build and image state with no lock while
// handlers read the same fields, so a poll during a build could render a
// half-updated image. Builds run on the real clock here while other
// goroutines poll every read path, so -race catches it if a write or a read
// ever goes back to skipping the lock.
func TestBuildsOnTheRealClockDoNotRaceWithReads(t *testing.T) {
	h := newRealHarness(t, time.Millisecond)
	const images = 12

	stop := make(chan struct{})
	var readers sync.WaitGroup
	poll := func(read func()) {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					read()
				}
			}
		}()
	}
	arn := func(i int) string { return imageARN(region, fmt.Sprintf("img-%d", i)) }
	poll(func() { h.do("GET", "/2025-09-09/microvm-images", nil) })
	poll(func() {
		for i := range images {
			h.do("GET", "/2025-09-09/microvm-images/"+arn(i), nil)
			h.do("GET", "/2025-09-09/microvm-images/"+arn(i)+"/versions", nil)
			h.do("GET", "/2025-09-09/microvm-images/"+arn(i)+"/versions/1.0/builds", nil)
		}
	})
	poll(func() {
		for i := range images {
			h.svc.ResolveRunnable(region, arn(i))
			h.svc.MemoryMiB(region, arn(i))
		}
		h.svc.BuildsInFlight(region)
	})

	var writers sync.WaitGroup
	for i := range images {
		writers.Add(1)
		go func() {
			defer writers.Done()
			if rec, _ := h.do("POST", "/2025-09-09/microvm-images", createBody(fmt.Sprintf("img-%d", i))); rec.Code != http.StatusCreated {
				t.Errorf("create img-%d: %d %s", i, rec.Code, rec.Body.String())
			}
		}()
	}
	writers.Wait()

	// Every image settles: version built, then the image a hop later.
	deadline := time.Now().Add(5 * time.Second)
	for i := 0; i < images; {
		if time.Now().After(deadline) {
			t.Fatalf("img-%d never settled", i)
		}
		if _, doc := h.do("GET", "/2025-09-09/microvm-images/"+arn(i), nil); doc["state"] == StateCreated {
			i++
			continue
		}
		time.Sleep(time.Millisecond)
	}

	// An update rebuilds while the readers are still going.
	for i := range images {
		if rec, _ := h.do("PUT", "/2025-09-09/microvm-images/"+arn(i), createBody("")); rec.Code != http.StatusOK {
			t.Errorf("update img-%d: %d", i, rec.Code)
		}
	}
	time.Sleep(10 * time.Millisecond)
	close(stop)
	readers.Wait()
}

type capQuota struct{ max int }

func (q capQuota) AllowSnapshotCreate(inFlight int) bool { return inFlight+1 <= q.max }

// The snapshot-create cap was checked in the handler and the image published
// later, so two concurrent creates could both see room for one. The check
// and the publish now share one acquisition of the lock.
func TestSnapshotQuotaHoldsUnderConcurrentCreates(t *testing.T) {
	h := newRealHarness(t, time.Hour)
	h.svc.SnapshotQuota = capQuota{max: 1}

	var created, throttled atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec, _ := h.do("POST", "/2025-09-09/microvm-images", createBody(fmt.Sprintf("img-%d", i)))
			switch rec.Code {
			case http.StatusCreated:
				created.Add(1)
			case http.StatusTooManyRequests:
				throttled.Add(1)
			default:
				t.Errorf("status %d: %s", rec.Code, rec.Body.String())
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 || throttled.Load() != 31 {
		t.Errorf("%d created, %d throttled; want 1 and 31", created.Load(), throttled.Load())
	}
}

// The same gap held for names: two concurrent creates of one name could both
// pass the exists check and the second would overwrite the first.
func TestConcurrentCreatesOfOneNameClaimItOnce(t *testing.T) {
	h := newRealHarness(t, time.Hour)

	var created atomic.Int32
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if rec, _ := h.do("POST", "/2025-09-09/microvm-images", createBody("img")); rec.Code == http.StatusCreated {
				created.Add(1)
			}
		}()
	}
	wg.Wait()
	if created.Load() != 1 {
		t.Errorf("%d creates of one name succeeded, want 1", created.Load())
	}
}
