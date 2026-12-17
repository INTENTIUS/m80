package paging

import (
	"net/url"
	"strings"
	"testing"
)

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func TestWalkTwoPages(t *testing.T) {
	items := []int{1, 2, 3, 4, 5}
	page, next, err := Slice(q("maxResults", "3"), Standard, 50, "s", items)
	if err != nil || len(page) != 3 || next == "" {
		t.Fatalf("first page %v next %q err %v", page, next, err)
	}
	page, next, err = Slice(q("maxResults", "3", "nextToken", next), Standard, 50, "s", items)
	if err != nil || len(page) != 2 || page[0] != 4 || next != "" {
		t.Fatalf("second page %v next %q err %v", page, next, err)
	}
}

func TestNoMaxResultsReturnsEverything(t *testing.T) {
	page, next, err := Slice(q(), Standard, 50, "s", make([]int, 120))
	if err != nil || len(page) != 120 || next != "" {
		t.Fatalf("got %d next %q err %v", len(page), next, err)
	}
}

func TestMaxResultsRange(t *testing.T) {
	for _, v := range []string{"0", "-1", "51", "x"} {
		_, _, err := Slice(q("maxResults", v), Standard, 50, "s", []int{1})
		if err == nil || err.Kind != BadRange {
			t.Errorf("maxResults=%s: %v", v, err)
		}
	}
	for _, v := range []string{"1", "50"} {
		if _, _, err := Slice(q("maxResults", v), Standard, 50, "s", []int{1}); err != nil {
			t.Errorf("maxResults=%s: %v", v, err)
		}
	}
	_, _, err := Slice(q("MaxItems", "101"), Names{"MaxItems", "Marker"}, 100, "s", []int{1})
	if err == nil || !strings.Contains(err.Message, "at 'maxItems'") || !strings.Contains(err.Message, "less than or equal to 100") {
		t.Errorf("MaxItems=101: %v", err)
	}
}

func TestBadTokens(t *testing.T) {
	items := []int{1, 2, 3}
	_, tok, _ := Slice(q("maxResults", "1"), Standard, 50, "a", items)
	cases := map[string]string{
		"not base64":      "!!!",
		"empty":           "",
		"no hash":         "MQ",
		"other filter":    tok, // minted for scope "a", presented to "b"
		"offset past end": "OTk.deadbeef",
		"negative offset": "LTE.deadbeef",
		"non-numeric":     "eC5hYmM",
	}
	for name, token := range cases {
		_, _, err := Slice(q("nextToken", token), Standard, 50, "b", items)
		if err == nil || err.Kind != BadToken {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestEnum(t *testing.T) {
	if v, err := Enum(q("State", "ACTIVE"), "State", "ACTIVE", "FAILED"); v != "ACTIVE" || err != nil {
		t.Errorf("valid: %q %v", v, err)
	}
	if _, err := Enum(q("State", "nope"), "State", "ACTIVE", "FAILED"); err == nil ||
		!strings.Contains(err.Message, "Member must satisfy enum value set: [ACTIVE, FAILED]") {
		t.Errorf("invalid: %v", err)
	}
}
