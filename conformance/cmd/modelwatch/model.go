package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// inventoryOp is one operation as the inventory records it. The conformance
// runner reads the same fields.
type inventoryOp struct {
	Operation    string   `json:"operation"`
	Service      string   `json:"service"`
	Method       string   `json:"method"`
	URI          string   `json:"uri"`
	ResponseCode int      `json:"responseCode"`
	Errors       []string `json:"errors"`
}

// shape is the part of a service-2 shape the watch compares: structure,
// targets, enum values and the constraint traits a client can trip over.
type shape struct {
	Type    string            `json:"type,omitempty"`
	Members map[string]string `json:"members,omitempty"`
	// Locations maps a member bound to the URI, query string or a header to
	// "<location> <wire name>", and a body member whose JSON key differs from
	// its name to "body <wire name>".
	Locations map[string]string `json:"locations,omitempty"`
	Required  []string          `json:"required,omitempty"`
	// IdempotencyTokens lists the members a client fills with a fresh token
	// when the caller leaves them out.
	IdempotencyTokens []string    `json:"idempotencyTokens,omitempty"`
	Enum              []string    `json:"enum,omitempty"`
	Element           string      `json:"element,omitempty"` // a list's member shape
	Key               string      `json:"key,omitempty"`     // a map's key shape
	Value             string      `json:"value,omitempty"`   // a map's value shape
	Min               json.Number `json:"min,omitempty"`
	Max               json.Number `json:"max,omitempty"`
	Pattern           string      `json:"pattern,omitempty"`
	Sensitive         bool        `json:"sensitive,omitempty"`
	Union             bool        `json:"union,omitempty"`
	// Retryable is the error's retryable trait: "throttling" or "retryable".
	Retryable  string `json:"retryable,omitempty"`
	HTTPStatus int    `json:"httpStatus,omitempty"` // an error's status code
	Fault      bool   `json:"fault,omitempty"`      // a server-side error
}

// serviceModel is the classic service-2.json shape that botocore publishes.
type serviceModel struct {
	Metadata struct {
		ServiceID   string `json:"serviceId"`
		SigningName string `json:"signingName"`
	} `json:"metadata"`
	Shapes map[string]struct {
		Type    string `json:"type"`
		Members map[string]struct {
			Shape            string `json:"shape"`
			Location         string `json:"location"`
			LocationName     string `json:"locationName"`
			IdempotencyToken bool   `json:"idempotencyToken"`
		} `json:"members"`
		Required  []string               `json:"required"`
		Enum      []string               `json:"enum"`
		Member    struct{ Shape string } `json:"member"`
		Key       struct{ Shape string } `json:"key"`
		Value     struct{ Shape string } `json:"value"`
		Min       json.Number            `json:"min"`
		Max       json.Number            `json:"max"`
		Pattern   string                 `json:"pattern"`
		Sensitive bool                   `json:"sensitive"`
		Union     bool                   `json:"union"`
		Retryable *struct {
			Throttling bool `json:"throttling"`
		} `json:"retryable"`
		Error *struct {
			HTTPStatusCode int `json:"httpStatusCode"`
		} `json:"error"`
		Fault bool `json:"fault"`
	} `json:"shapes"`
	Operations map[string]struct {
		HTTP struct {
			Method       string `json:"method"`
			RequestURI   string `json:"requestUri"`
			ResponseCode int    `json:"responseCode"`
		} `json:"http"`
		Errors []struct {
			Shape string `json:"shape"`
		} `json:"errors"`
	} `json:"operations"`
}

// model is one service's model reduced to what the inventory holds.
type model struct {
	ServiceID   string
	SigningName string
	Operations  map[string]inventoryOp
	Shapes      map[string]shape
}

func parseServiceModel(raw []byte) (model, error) {
	var m serviceModel
	if err := json.Unmarshal(raw, &m); err != nil {
		return model{}, err
	}
	if m.Metadata.ServiceID == "" || len(m.Operations) == 0 {
		return model{}, fmt.Errorf("not a service-2 model: no serviceId or no operations")
	}
	out := model{
		ServiceID:   m.Metadata.ServiceID,
		SigningName: m.Metadata.SigningName,
		Operations:  map[string]inventoryOp{},
		Shapes:      map[string]shape{},
	}
	for name, op := range m.Operations {
		errs := make([]string, 0, len(op.Errors))
		for _, e := range op.Errors {
			errs = append(errs, e.Shape)
		}
		sort.Strings(errs)
		out.Operations[name] = inventoryOp{
			Operation:    name,
			Service:      m.Metadata.ServiceID,
			Method:       op.HTTP.Method,
			URI:          op.HTTP.RequestURI,
			ResponseCode: op.HTTP.ResponseCode,
			Errors:       errs,
		}
	}
	for name, sh := range m.Shapes {
		s := shape{
			Type:      sh.Type,
			Element:   sh.Member.Shape,
			Key:       sh.Key.Shape,
			Value:     sh.Value.Shape,
			Min:       sh.Min,
			Max:       sh.Max,
			Pattern:   sh.Pattern,
			Sensitive: sh.Sensitive,
			Union:     sh.Union,
			Fault:     sh.Fault,
		}
		if len(sh.Members) > 0 {
			s.Members = map[string]string{}
			for k, v := range sh.Members {
				s.Members[k] = v.Shape
				loc := strings.TrimSpace(v.Location + " " + v.LocationName)
				if v.Location == "" && v.LocationName != "" {
					// A body member under another JSON key: m80 must
					// read and write that key, not the member's name.
					loc = "body " + v.LocationName
				}
				if loc != "" {
					if s.Locations == nil {
						s.Locations = map[string]string{}
					}
					s.Locations[k] = loc
				}
				if v.IdempotencyToken {
					s.IdempotencyTokens = append(s.IdempotencyTokens, k)
				}
			}
			sort.Strings(s.IdempotencyTokens)
		}
		if len(sh.Required) > 0 {
			s.Required = sortedCopy(sh.Required)
		}
		if len(sh.Enum) > 0 {
			s.Enum = sortedCopy(sh.Enum)
		}
		if sh.Retryable != nil {
			s.Retryable = "retryable"
			if sh.Retryable.Throttling {
				s.Retryable = "throttling"
			}
		}
		if sh.Error != nil {
			s.HTTPStatus = sh.Error.HTTPStatusCode
		}
		// A shape that is only its type (a bare string, boolean or
		// timestamp) carries nothing a client can get wrong, and listing
		// every one would bury the shapes that matter.
		if len(shapeFacts(s)) <= 1 {
			continue
		}
		out.Shapes[name] = s
	}
	return out, nil
}

func sortedCopy(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
