package managedimages

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/intentius/m80/conformance"
)

// The page-size bound is maxResults, a constant shared by both operations.
// This test holds it to each operation's shape in the inventory, so a limit
// AWS moves fails here when `modelwatch -update` copies it in.
func TestPageSizeIsTheModels(t *testing.T) {
	srv := newServer()
	for path, shape := range map[string]string{
		"/2025-09-09/managed-microvm-images":                   "ListManagedMicrovmImagesInputMaxResultsInteger",
		"/2025-09-09/managed-microvm-images/al2023-1/versions": "ListManagedMicrovmImageVersionsInputMaxResultsInteger",
	} {
		min, max := conformance.Range("Lambda Microvms", shape)
		for n, want := range map[int]int{
			min - 1: http.StatusBadRequest,
			min:     http.StatusOK,
			max:     http.StatusOK,
			max + 1: http.StatusBadRequest,
		} {
			rec := httptest.NewRecorder()
			srv.ServeHTTP(rec, signedFor("us-east-2", "GET", path+"?maxResults="+strconv.Itoa(n)))
			if rec.Code != want {
				t.Errorf("%s maxResults=%d: %d, want %d (%s)", shape, n, rec.Code, want, rec.Body.String())
			}
		}
	}
}
