package paging

import (
	"net/url"
	"strings"
	"testing"
)

func id(i int) string { return Num(int64(i)) }

func q(kv ...string) url.Values {
	v := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		v.Set(kv[i], kv[i+1])
	}
	return v
}

func TestWalkTwoPages(t *testing.T) {
	items := []int{1, 2, 3, 4, 5}
	page, next, err := Slice(q("maxResults", "3"), Standard, 50, "s", items, id)
	if err != nil || len(page) != 3 || next == "" {
		t.Fatalf("first page %v next %q err %v", page, next, err)
	}
	page, next, err = Slice(q("maxResults", "3", "nextToken", next), Standard, 50, "s", items, id)
	if err != nil || len(page) != 2 || page[0] != 4 || next != "" {
		t.Fatalf("second page %v next %q err %v", page, next, err)
	}
}

func TestNoMaxResultsReturnsEverything(t *testing.T) {
	page, next, err := Slice(q(), Standard, 50, "s", make([]int, 120), id)
	if err != nil || len(page) != 120 || next != "" {
		t.Fatalf("got %d next %q err %v", len(page), next, err)
	}
}

func TestMaxResultsRange(t *testing.T) {
	for _, v := range []string{"0", "-1", "51", "x"} {
		_, _, err := Slice(q("maxResults", v), Standard, 50, "s", []int{1}, id)
		if err == nil || err.Kind != BadRange {
			t.Errorf("maxResults=%s: %v", v, err)
		}
	}
	for _, v := range []string{"1", "50"} {
		if _, _, err := Slice(q("maxResults", v), Standard, 50, "s", []int{1}, id); err != nil {
			t.Errorf("maxResults=%s: %v", v, err)
		}
	}
	_, _, err := Slice(q("MaxItems", "101"), Names{"MaxItems", "Marker"}, 100, "s", []int{1}, id)
	if err == nil || !strings.Contains(err.Message, "at 'maxItems'") || !strings.Contains(err.Message, "less than or equal to 100") {
		t.Errorf("MaxItems=101: %v", err)
	}
}

func TestBadTokens(t *testing.T) {
	items := []int{1, 2, 3}
	_, tok, _ := Slice(q("maxResults", "1"), Standard, 50, "a", items, id)
	cases := map[string]string{
		"not base64":   "!!!",
		"empty":        "",
		"no hash":      "MQ",
		"other filter": tok, // minted for scope "a", presented to "b"
		"no separator": "eC5hYmM",
	}
	for name, token := range cases {
		_, _, err := Slice(q("nextToken", token), Standard, 50, "b", items, id)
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

func TestTokenSurvivesCreateAndDelete(t *testing.T) {
	items := []int{10, 20, 30, 40, 50}
	page, tok, _ := Slice(q("maxResults", "2"), Standard, 50, "s", items, id)
	if len(page) != 2 || page[1] != 20 {
		t.Fatalf("first page %v", page)
	}
	// 20 is deleted, 15 and 60 are created, between the calls.
	items = []int{10, 15, 30, 40, 50, 60}
	page, tok, err := Slice(q("maxResults", "2", "nextToken", tok), Standard, 50, "s", items, id)
	if err != nil || len(page) != 2 || page[0] != 30 || page[1] != 40 || tok == "" {
		t.Fatalf("second page %v %q %v", page, tok, err)
	}
	page, tok, err = Slice(q("maxResults", "2", "nextToken", tok), Standard, 50, "s", items, id)
	if err != nil || len(page) != 2 || page[0] != 50 || page[1] != 60 || tok != "" {
		t.Fatalf("third page %v %q %v", page, tok, err)
	}
}

func TestUnorderedInputIsSorted(t *testing.T) {
	page, _, err := Slice(q(), Standard, 50, "s", []int{3, 1, 2}, id)
	if err != nil || page[0] != 1 || page[2] != 3 {
		t.Fatalf("%v %v", page, err)
	}
}

func TestDescAndNumKeys(t *testing.T) {
	if !(Desc(3) < Desc(1) && Num(2) < Num(10) && NumString("9") < NumString("10") && NumString("10") < NumString("x")) {
		t.Fatal("key order")
	}
}
