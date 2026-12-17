package vms

import (
	"net/http"
	"net/url"
	"testing"
)

func TestListFiltersAndPages(t *testing.T) {
	h := newHarness(t, stubImages{runnable: true, older: map[string]bool{"0.9": true}})
	for i := 0; i < 3; i++ {
		h.run(t)
	}
	h.do("POST", "/2025-09-09/microvms", map[string]any{"imageIdentifier": imgArn, "imageVersion": "0.9"})
	const path = "/2025-09-09/microvms"
	count := func(q string) int {
		_, doc := h.do("GET", path+q, nil)
		return len(doc["items"].([]any))
	}

	if n := count(""); n != 4 {
		t.Fatalf("unfiltered %d", n)
	}
	for q, want := range map[string]int{
		"?imageIdentifier=img":                        4,
		"?imageIdentifier=" + url.QueryEscape(imgArn): 4,
		"?imageIdentifier=other":                      0,
		"?imageVersion=0.9":                           1,
		"?imageIdentifier=img&imageVersion=1.0":       3,
	} {
		if n := count(q); n != want {
			t.Errorf("%s: %d, want %d", q, n, want)
		}
	}

	_, p1 := h.do("GET", path+"?maxResults=3", nil)
	tok, _ := p1["nextToken"].(string)
	if tok == "" || len(p1["items"].([]any)) != 3 {
		t.Fatalf("page 1: %v", p1)
	}
	_, p2 := h.do("GET", path+"?maxResults=3&nextToken="+url.QueryEscape(tok), nil)
	if p2["nextToken"] != nil || len(p2["items"].([]any)) != 1 {
		t.Fatalf("page 2: %v", p2)
	}
	for _, bad := range []string{"maxResults=0", "maxResults=51", "nextToken=garbage", "imageVersion=1.0&maxResults=3&nextToken=" + url.QueryEscape(tok)} {
		rec, _ := h.do("GET", path+"?"+bad, nil)
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" {
			t.Errorf("%s: %d", bad, rec.Code)
		}
	}
}
