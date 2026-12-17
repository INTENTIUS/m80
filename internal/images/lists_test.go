package images

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func names(doc map[string]any) []string {
	var out []string
	for _, it := range doc["items"].([]any) {
		out = append(out, it.(map[string]any)["name"].(string))
	}
	return out
}

func TestListImagesFiltersAndPages(t *testing.T) {
	h := newHarness(t, nil)
	for _, n := range []string{"web-a", "web-b", "worker", "web-c"} {
		h.createImage(t, n)
	}
	const base = "/2025-09-09/microvm-images"

	_, doc := h.do("GET", base+"?nameFilter=web", nil)
	if got := strings.Join(names(doc), ","); got != "web-a,web-b,web-c" || doc["nextToken"] != nil {
		t.Fatalf("nameFilter: %s next %v", got, doc["nextToken"])
	}

	_, p1 := h.do("GET", base+"?nameFilter=web&maxResults=2", nil)
	tok, _ := p1["nextToken"].(string)
	if tok == "" || strings.Join(names(p1), ",") != "web-a,web-b" {
		t.Fatalf("page 1: %v", p1)
	}
	_, p2 := h.do("GET", base+"?nameFilter=web&maxResults=2&nextToken="+url.QueryEscape(tok), nil)
	if strings.Join(names(p2), ",") != "web-c" || p2["nextToken"] != nil {
		t.Fatalf("page 2: %v", p2)
	}

	// The token belongs to its filter.
	rec, _ := h.do("GET", base+"?maxResults=2&nextToken="+url.QueryEscape(tok), nil)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
		t.Errorf("token replayed on another filter: %d %s", rec.Code, rec.Header().Get("X-Amzn-Errortype"))
	}
	for _, bad := range []string{"maxResults=0", "maxResults=51", "nextToken=garbage"} {
		rec, _ := h.do("GET", base+"?"+bad, nil)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Header().Get("X-Amzn-Errortype"))
		}
	}
}

func TestListVersionsPages(t *testing.T) {
	h := newHarness(t, nil)
	arn := h.createImage(t, "img")
	h.settle()
	path := "/2025-09-09/microvm-images/" + arn + "/versions"
	_, doc := h.do("GET", path+"?maxResults=1", nil)
	if len(doc["items"].([]any)) != 1 {
		t.Fatalf("items: %v", doc["items"])
	}
	if rec, _ := h.do("GET", path+"?nextToken=bad", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad token: %d", rec.Code)
	}
}

func TestListBuildsFilters(t *testing.T) {
	h := newHarness(t, nil)
	arn := h.createImage(t, "img")
	h.settle()
	path := "/2025-09-09/microvm-images/" + arn + "/versions/1.0/builds"
	_, all := h.do("GET", path, nil)
	n := len(all["items"].([]any))
	if n == 0 {
		t.Fatal("no builds")
	}
	first := all["items"].([]any)[0].(map[string]any)
	arch := first["architecture"].(string)
	_, same := h.do("GET", path+"?architecture="+arch, nil)
	if len(same["items"].([]any)) != n {
		t.Errorf("architecture=%s dropped builds", arch)
	}
	other := map[string]string{"ARM_64": "X86_64", "X86_64": "ARM_64"}[arch]
	_, none := h.do("GET", path+"?architecture="+other, nil)
	if len(none["items"].([]any)) != 0 {
		t.Errorf("architecture=%s kept builds", other)
	}
	_, none = h.do("GET", path+"?chipsetGeneration=nope", nil)
	if len(none["items"].([]any)) != 0 {
		t.Errorf("chipsetGeneration=nope kept builds")
	}
	for _, bad := range []string{"architecture=ARM", "chipset=AMD", "maxResults=51"} {
		if rec, _ := h.do("GET", path+"?"+bad, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}
