// Package paging is the one place every List operation reads maxResults and
// nextToken, applies them to an already filtered, stably ordered slice, and
// refuses what the model refuses.
package paging

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/intentius/m80/internal/api"
)

// Names are the query parameters an operation pages with. The MicroVMs model
// uses maxResults and nextToken; the Lambda Core connector operations use
// MaxItems and Marker.
type Names struct{ Max, Token string }

// Standard is maxResults and nextToken.
var Standard = Names{Max: "maxResults", Token: "nextToken"}

// Kind says which check an Error failed, so a handler can pick the error type
// its model lists.
type Kind int

const (
	// BadRange is a maxResults outside the model's range, or not a number.
	BadRange Kind = iota + 1
	// BadToken is a token that is malformed, stale or from another query.
	BadToken
	// BadFilter is a filter value outside its enum.
	BadFilter
)

// Error is a refused list request.
type Error struct {
	Kind    Kind
	Message string
}

// Write answers err as the model's 400 ValidationException.
func (e *Error) Write(w http.ResponseWriter) {
	api.WriteError(w, http.StatusBadRequest, "ValidationException", map[string]any{"message": e.Message})
}

// Enum checks that a filter, when present, is one of allowed, in the
// constraint layer's wording.
func Enum(q url.Values, name string, allowed ...string) (string, *Error) {
	v := q.Get(name)
	if v == "" {
		return "", nil
	}
	for _, a := range allowed {
		if v == a {
			return v, nil
		}
	}
	return "", &Error{BadFilter, fmt.Sprintf(
		"1 validation error detected: Value '%s' at '%s' failed to satisfy constraint: Member must satisfy enum value set: [%s]",
		v, lowerFirst(name), strings.Join(allowed, ", "))}
}

func lowerFirst(s string) string { return strings.ToLower(s[:1]) + s[1:] }

// Slice returns the requested page of items and the token for the next one,
// or "" when none remains. Items are put in key order, where key is unique per
// item and never changes, so a token holding the last key returned resumes
// after it however the list changed between calls: an item present on both
// calls is neither skipped nor repeated. scope names the query the token
// belongs to: the operation, its path identifiers and every filter value. A
// token minted for another scope is refused. Without maxResults every item
// comes back.
func Slice[T any](q url.Values, n Names, maxLimit int, scope string, items []T, key func(T) string) ([]T, string, *Error) {
	// UNRECORDED: list-sort-order — extrapolate
	// The order of a List was never recorded. m80 orders each by a stable
	// key unique to the item, which the caller names beside the call: name
	// for named resources, creation time then id for the rest, version
	// number for versions. Paging is then deterministic.
	// UNRECORDED: list-default-page — omit
	// With no maxResults the service's default page size was never recorded.
	// m80 returns every item rather than invent a size a client would page by.
	limit := len(items)
	if raw := q.Get(n.Max); q.Has(n.Max) {
		v, err := strconv.Atoi(raw)
		if err != nil {
			return nil, "", &Error{BadRange, fmt.Sprintf(
				"1 validation error detected: Value '%s' at '%s' failed to satisfy constraint: Member must be an integer",
				raw, lowerFirst(n.Max))}
		}
		if v < 1 {
			return nil, "", rangeError(raw, n.Max, "greater than or equal to 1")
		}
		if v > maxLimit {
			return nil, "", rangeError(raw, n.Max, fmt.Sprintf("less than or equal to %d", maxLimit))
		}
		limit = v
	}
	after, resume := "", false
	if q.Has(n.Token) {
		var ok bool
		if after, ok = decode(q.Get(n.Token), scope); !ok {
			// UNRECORDED: list-bad-token — extrapolate
			// The model gives a malformed or stale token ValidationException,
			// and the message wording was never recorded. m80 refuses a token
			// it did not issue, or one issued for a different operation,
			// path or filter. A token never goes stale: it holds the last key
			// returned, so the item it names may be deleted and the next page
			// still starts after it.
			return nil, "", &Error{BadToken, "Invalid " + lowerFirst(n.Token) + ": it is malformed, or was issued for a different request"}
		}
		resume = true
	}
	keyed := make([]keyedItem[T], len(items))
	for i, it := range items {
		keyed[i] = keyedItem[T]{key(it), it}
	}
	sort.SliceStable(keyed, func(i, j int) bool { return keyed[i].key < keyed[j].key })
	if resume {
		keyed = keyed[sort.Search(len(keyed), func(i int) bool { return keyed[i].key > after }):]
	}
	more := len(keyed) > limit
	if more {
		keyed = keyed[:limit]
	}
	page := make([]T, len(keyed))
	for i, k := range keyed {
		page[i] = k.item
	}
	if !more {
		return page, "", nil
	}
	return page, encode(keyed[len(keyed)-1].key, scope), nil
}

type keyedItem[T any] struct {
	key  string
	item T
}

// Num renders a non-negative number as a key part that sorts numerically.
func Num(n int64) string { return fmt.Sprintf("%020d", n) }

// NumString is Num for a decimal string such as an image version. A string
// that is not a number sorts after every number, by its text.
func NumString(s string) string {
	if n, err := strconv.ParseInt(s, 10, 64); err == nil && n >= 0 {
		return Num(n)
	}
	return "~" + s
}

// Desc renders a non-negative number as a key part that sorts newest first.
func Desc(n int64) string { return Num(math.MaxInt64 - n) }

func rangeError(raw, name, bound string) *Error {
	return &Error{BadRange, fmt.Sprintf(
		"1 validation error detected: Value '%s' at '%s' failed to satisfy constraint: Member must have value %s",
		raw, lowerFirst(name), bound)}
}

// A token is the base64 of "hash.lastKey", the hash being the start of a
// SHA-256 of the scope. Opaque to a client, and enough to refuse a token
// replayed against other filters.
func hash(scope string) string {
	sum := sha256.Sum256([]byte(scope))
	return hex.EncodeToString(sum[:6])
}

func encode(lastKey, scope string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(hash(scope) + "." + lastKey))
}

func decode(token, scope string) (string, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return "", false
	}
	h, key, ok := strings.Cut(string(raw), ".")
	if !ok || h != hash(scope) {
		return "", false
	}
	return key, true
}

// Next renders the token member of a response: the token, or an explicit null
// when no page remains.
func Next(token string) any {
	if token == "" {
		return nil
	}
	return token
}
