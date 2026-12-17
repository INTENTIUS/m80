package connectors

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
)

// The name check ran in the handler and the create in the service, so
// concurrent creates of one name each passed the check: duplicates in most
// rounds. Exactly one may win; the rest are the recorded conflict.
func TestConcurrentCreatesOfOneNameMakeOne(t *testing.T) {
	for round := 0; round < 20; round++ {
		h := newHarness(t)
		codes := make([]int, 8)
		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				rec, _ := h.do("POST", "/2026-04-04/network-connectors", createBody("dup", func(b map[string]any) {
					b["ClientToken"] = fmt.Sprintf("tok-%d", i)
				}))
				codes[i] = rec.Code
			}(i)
		}
		wg.Wait()
		n := 0
		for _, c := range h.svc.List(region) {
			if c.Name == "dup" {
				n++
			}
		}
		accepted := 0
		for _, c := range codes {
			if c == http.StatusAccepted {
				accepted++
			}
		}
		if n != 1 || accepted != 1 {
			t.Fatalf("round %d: %d connectors named dup, %d accepted (%v)", round, n, accepted, codes)
		}
	}
}

// Retries with one ClientToken all get the one connector.
func TestConcurrentRetriesWithOneClientTokenMakeOne(t *testing.T) {
	h := newHarness(t)
	ids := make([]string, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, doc := h.do("POST", "/2026-04-04/network-connectors", createBody("same"))
			ids[i], _ = doc["Id"].(string)
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id == "" || id != ids[0] {
			t.Fatalf("ids %v, want one", ids)
		}
	}
}

// The not-DELETING check ran on a snapshot before the update; it is now
// made under the update's own lock.
func TestUpdateOfADeletingConnectorIsRefused(t *testing.T) {
	h := newHarness(t)
	id, _ := h.create(t, "conn")
	h.clk.Advance(hop)
	conn, _ := h.svc.Get(region, id)
	h.svc.Delete(conn)
	if err := h.svc.Update(conn, nil, ""); err != ErrDeleting {
		t.Fatalf("update of a DELETING connector: %v, want ErrDeleting", err)
	}
	if s := h.svc.Snapshot(conn); s.LastUpdateStatus != nil {
		t.Errorf("a refused update set LastUpdateStatus %v", *s.LastUpdateStatus)
	}
}

// A run must not take a connector that is on its way out.
func TestDeletingConnectorDoesNotResolve(t *testing.T) {
	h := newHarness(t)
	id, _ := h.create(t, "conn")
	h.clk.Advance(hop)
	if _, _, ok := h.svc.ResolveConnector(region, id); !ok {
		t.Fatal("an ACTIVE connector did not resolve")
	}
	conn, _ := h.svc.Get(region, id)
	h.svc.Delete(conn)
	if _, _, ok := h.svc.ResolveConnector(region, id); ok {
		t.Error("a DELETING connector resolved")
	}
}
