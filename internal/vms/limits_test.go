package vms

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/intentius/m80/conformance"
)

// The page-size bound is written in the handler. This test holds it to the
// inventory, so a limit AWS moves fails here when `modelwatch -update`
// copies it in.
func TestPageSizeIsTheModels(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true})
	h.run(t)
	min, max := conformance.Range("Lambda Microvms", "ListMicrovmsRequestMaxResultsInteger")
	for n, want := range map[int]int{
		min - 1: http.StatusBadRequest,
		min:     http.StatusOK,
		max:     http.StatusOK,
		max + 1: http.StatusBadRequest,
	} {
		rec, _ := h.do("GET", "/2025-09-09/microvms?maxResults="+strconv.Itoa(n), nil)
		if rec.Code != want {
			t.Errorf("maxResults=%d: %d, want %d (%s)", n, rec.Code, want, rec.Body.String())
		}
	}
}
