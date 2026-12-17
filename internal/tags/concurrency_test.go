package tags

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/images"
	"github.com/intentius/m80/internal/store"
)

// TagResource was a get, a merge and a set, each holding the owner's lock on
// its own, so concurrent calls each wrote back a map missing the others' keys:
// sixteen 204s and fewer than sixteen keys stored. Untag had the same shape.
func TestConcurrentTagAndUntagLoseNothing(t *testing.T) {
	for round := 0; round < 20; round++ {
		clk := clock.NewTest(time.Date(2026, 7, 30, 6, 0, 0, 0, time.UTC))
		st := store.New()
		srv := api.NewServer(clk, st, "test")
		is := images.NewService(clk, st, time.Second)
		if _, err := is.Create(region, "img", images.Spec{}); err != nil {
			t.Fatal(err)
		}
		Register(srv, is)
		h := &harness{srv: srv}
		arn := "arn:aws:lambda:us-east-1:000000000000:microvm-image:img"
		// Eight keys to remove, tagged up front.
		seed := map[string]string{}
		for i := 0; i < 8; i++ {
			seed[fmt.Sprintf("old%d", i)] = "v"
		}
		is.SetTags(region, arn, seed)

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(2)
			go func(i int) {
				defer wg.Done()
				rec, _ := h.do("POST", "/2017-03-31/tags/"+arn, map[string]any{"Tags": map[string]string{fmt.Sprintf("k%d", i): "v"}})
				if rec.Code != http.StatusNoContent {
					t.Errorf("tag %d: %d", i, rec.Code)
				}
			}(i)
			go func(i int) {
				defer wg.Done()
				rec, _ := h.do("DELETE", fmt.Sprintf("/2017-03-31/tags/%s?tagKeys=old%d", arn, i%8), nil)
				if rec.Code != http.StatusNoContent {
					t.Errorf("untag %d: %d", i, rec.Code)
				}
			}(i)
		}
		wg.Wait()
		got, _ := is.Tags(region, arn)
		if len(got) != 16 {
			t.Fatalf("round %d: %d keys stored after 16 tags and every old key untagged, want 16: %v", round, len(got), got)
		}
	}
}
