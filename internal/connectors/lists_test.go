package connectors

import (
	"net/http"
	"net/url"
	"testing"
)

func TestListFiltersAndPages(t *testing.T) {
	h := newHarness(t)
	for _, n := range []string{"a", "b", "c"} {
		rec, _ := h.do("POST", "/2026-04-04/network-connectors", createBody(n, func(b map[string]any) { b["ClientToken"] = "tok-" + n }))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("create %s: %d %s", n, rec.Code, rec.Body.String())
		}
	}
	const path = "/2026-04-04/network-connectors"

	_, doc := h.do("GET", path+"?State=ACTIVE", nil)
	if len(doc["NetworkConnectors"].([]any)) != 0 {
		t.Fatalf("ACTIVE before settling: %v", doc)
	}
	_, doc = h.do("GET", path+"?State=PENDING", nil)
	if len(doc["NetworkConnectors"].([]any)) != 3 {
		t.Fatalf("PENDING: %v", doc)
	}

	_, p1 := h.do("GET", path+"?MaxItems=2", nil)
	tok, _ := p1["NextMarker"].(string)
	if tok == "" || len(p1["NetworkConnectors"].([]any)) != 2 {
		t.Fatalf("page 1: %v", p1)
	}
	_, p2 := h.do("GET", path+"?MaxItems=2&Marker="+url.QueryEscape(tok), nil)
	if _, has := p2["NextMarker"]; has || len(p2["NetworkConnectors"].([]any)) != 1 {
		t.Fatalf("page 2: %v", p2)
	}

	rec, _ := h.do("GET", path+"?Marker=garbage", nil)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "InvalidParameterValueException" {
		t.Errorf("bad marker: %d %s", rec.Code, rec.Header().Get("X-Amzn-Errortype"))
	}
	for _, bad := range []string{"MaxItems=0", "MaxItems=101", "State=BOGUS"} {
		rec, _ := h.do("GET", path+"?"+bad, nil)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
			t.Errorf("%s: %d %s", bad, rec.Code, rec.Header().Get("X-Amzn-Errortype"))
		}
	}
}
