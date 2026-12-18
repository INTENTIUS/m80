package images

import (
	"net/http"
	"strconv"
	"testing"

	"github.com/intentius/m80/conformance"
)

// The page-size bound is maxResultsLimit, a constant shared by three
// operations. This test holds it to each operation's shape in the inventory,
// so a limit AWS moves fails here when `modelwatch -update` copies it in.
func TestPageSizeIsTheModels(t *testing.T) {
	h := newHarness(t, nil)
	arn := h.createImage(t, "img")
	h.settle()
	base := "/2025-09-09/microvm-images"
	for path, shape := range map[string]string{
		base:                           "ListMicrovmImagesRequestMaxResultsInteger",
		base + "/" + arn + "/versions": "ListMicrovmImageVersionsInputMaxResultsInteger",
		base + "/" + arn + "/versions/1.0/builds": "ListMicrovmImageBuildsInputMaxResultsInteger",
	} {
		min, max := conformance.Range("Lambda Microvms", shape)
		for n, want := range map[int]int{
			min - 1: http.StatusBadRequest,
			min:     http.StatusOK,
			max:     http.StatusOK,
			max + 1: http.StatusBadRequest,
		} {
			rec, _ := h.do("GET", path+"?maxResults="+strconv.Itoa(n), nil)
			if rec.Code != want {
				t.Errorf("%s maxResults=%d: %d, want %d (%s)", shape, n, rec.Code, want, rec.Body.String())
			}
		}
	}
}
