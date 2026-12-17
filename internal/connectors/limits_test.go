package connectors

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/intentius/m80/conformance"
)

// The page-size bound and the compute-resource list's length are written in
// the handlers. These tests hold them to the inventory, so a limit AWS moves
// fails here when `modelwatch -update` copies it in.

func TestPageSizeIsTheModels(t *testing.T) {
	h := newHarness(t)
	id, _ := h.create(t, "conn")
	min, max := conformance.Range("Lambda Core", "MaxHundredListItems")
	for _, path := range []string{"/2026-04-04/network-connectors", connPath + id + "/versions"} {
		for n, want := range map[int]int{
			min - 1: http.StatusBadRequest,
			min:     http.StatusOK,
			max:     http.StatusOK,
			max + 1: http.StatusBadRequest,
		} {
			rec, _ := h.do("GET", path+"?MaxItems="+strconv.Itoa(n), nil)
			if rec.Code != want {
				t.Errorf("%s MaxItems=%d: %d, want %d (%s)", path, n, rec.Code, want, rec.Body.String())
			}
		}
	}
}

func TestComputeResourceTypesLengthIsTheModels(t *testing.T) {
	h := newHarness(t)
	_, max := conformance.Range("Lambda Core", "AssociatedComputeResourceTypesList")
	types := func(n int) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = ComputeResourceMicroVM
		}
		return out
	}
	for n, want := range map[int]int{max: http.StatusAccepted, max + 1: http.StatusBadRequest} {
		body := createBody("conn-"+strconv.Itoa(n), func(b map[string]any) {
			b["ClientToken"] = "tok-" + strconv.Itoa(n)
			vpc(b)["AssociatedComputeResourceTypes"] = types(n)
		})
		if rec, _ := h.do("POST", "/2026-04-04/network-connectors", body); rec.Code != want {
			t.Errorf("%d types: %d, want %d (%s)", n, rec.Code, want, rec.Body.String())
		}
	}
}
