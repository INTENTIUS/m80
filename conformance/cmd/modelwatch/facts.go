package main

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// facts is a model or an inventory flattened to entity -> attribute -> value.
// An entity is "op <Name>" or "shape <Service>/<Name>". Set-like attributes
// ("error X", "enum V", "required M") have an empty value. Flattening lets one
// diff and one update cover every kind of change, and gives each finding a
// stable one-line name that the accepted list can quote.
type facts map[string]map[string]string

func opEntity(name string) string             { return "op " + name }
func shapeEntity(service, name string) string { return "shape " + service + "/" + name }

func opFacts(o inventoryOp) map[string]string {
	f := map[string]string{
		"service": o.Service,
		"route":   o.Method + " " + o.URI,
		"status":  strconv.Itoa(o.ResponseCode),
	}
	for _, e := range o.Errors {
		f["error "+e] = ""
	}
	return f
}

func shapeFacts(s shape) map[string]string {
	f := map[string]string{}
	set := func(k, v string) {
		if v != "" {
			f[k] = v
		}
	}
	set("type", s.Type)
	for m, t := range s.Members {
		f["member "+m] = t
	}
	for m, l := range s.Locations {
		f["location "+m] = l
	}
	for _, m := range s.Required {
		f["required "+m] = ""
	}
	for _, m := range s.IdempotencyTokens {
		f["idempotencyToken "+m] = ""
	}
	for _, v := range s.Enum {
		f["enum "+v] = ""
	}
	set("element", s.Element)
	set("key", s.Key)
	set("value", s.Value)
	set("min", s.Min.String())
	set("max", s.Max.String())
	set("pattern", s.Pattern)
	if s.Sensitive {
		f["sensitive"] = "true"
	}
	if s.Union {
		f["union"] = "true"
	}
	set("retryable", s.Retryable)
	if s.HTTPStatus != 0 {
		f["httpStatus"] = strconv.Itoa(s.HTTPStatus)
	}
	if s.Fault {
		f["fault"] = "true"
	}
	return f
}

func flatten(ops map[string]inventoryOp, shapes map[string]map[string]shape) facts {
	out := facts{}
	for name, o := range ops {
		out[opEntity(name)] = opFacts(o)
	}
	for svc, byName := range shapes {
		for name, s := range byName {
			out[shapeEntity(svc, name)] = shapeFacts(s)
		}
	}
	return out
}

// unflatten turns facts back into the inventory's operations and shapes.
func unflatten(f facts) ([]inventoryOp, map[string]map[string]shape, error) {
	var ops []inventoryOp
	shapes := map[string]map[string]shape{}
	for entity, attrs := range f {
		switch {
		case strings.HasPrefix(entity, "op "):
			o, err := opFromFacts(strings.TrimPrefix(entity, "op "), attrs)
			if err != nil {
				return nil, nil, err
			}
			ops = append(ops, o)
		case strings.HasPrefix(entity, "shape "):
			id := strings.TrimPrefix(entity, "shape ")
			i := strings.LastIndex(id, "/")
			if i < 0 {
				return nil, nil, fmt.Errorf("malformed entity %q", entity)
			}
			s, err := shapeFromFacts(attrs)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", entity, err)
			}
			if shapes[id[:i]] == nil {
				shapes[id[:i]] = map[string]shape{}
			}
			shapes[id[:i]][id[i+1:]] = s
		default:
			return nil, nil, fmt.Errorf("unknown entity %q", entity)
		}
	}
	sort.Slice(ops, func(i, j int) bool {
		if ops[i].Service != ops[j].Service {
			// Lambda Microvms first, as the inventory has always listed it.
			return ops[i].Service > ops[j].Service
		}
		return ops[i].Operation < ops[j].Operation
	})
	return ops, shapes, nil
}

func opFromFacts(name string, attrs map[string]string) (inventoryOp, error) {
	o := inventoryOp{Operation: name, Service: attrs["service"], Errors: []string{}}
	method, uri, ok := strings.Cut(attrs["route"], " ")
	if !ok {
		return o, fmt.Errorf("op %s: malformed route %q", name, attrs["route"])
	}
	o.Method, o.URI = method, uri
	code, err := strconv.Atoi(attrs["status"])
	if err != nil {
		return o, fmt.Errorf("op %s: status: %w", name, err)
	}
	o.ResponseCode = code
	for k := range attrs {
		if e, ok := strings.CutPrefix(k, "error "); ok {
			o.Errors = append(o.Errors, e)
		}
	}
	sort.Strings(o.Errors)
	return o, nil
}

func shapeFromFacts(attrs map[string]string) (shape, error) {
	var s shape
	for k, v := range attrs {
		kind, arg, _ := strings.Cut(k, " ")
		switch kind {
		case "type":
			s.Type = v
		case "member":
			if s.Members == nil {
				s.Members = map[string]string{}
			}
			s.Members[arg] = v
		case "location":
			if s.Locations == nil {
				s.Locations = map[string]string{}
			}
			s.Locations[arg] = v
		case "required":
			s.Required = append(s.Required, arg)
		case "idempotencyToken":
			s.IdempotencyTokens = append(s.IdempotencyTokens, arg)
		case "enum":
			s.Enum = append(s.Enum, arg)
		case "element":
			s.Element = v
		case "key":
			s.Key = v
		case "value":
			s.Value = v
		case "min":
			s.Min = json.Number(v)
		case "max":
			s.Max = json.Number(v)
		case "pattern":
			s.Pattern = v
		case "sensitive":
			s.Sensitive = v == "true"
		case "union":
			s.Union = v == "true"
		case "retryable":
			s.Retryable = v
		case "httpStatus":
			n, err := strconv.Atoi(v)
			if err != nil {
				return s, fmt.Errorf("httpStatus: %w", err)
			}
			s.HTTPStatus = n
		case "fault":
			s.Fault = v == "true"
		default:
			return s, fmt.Errorf("unknown attribute %q", k)
		}
	}
	sort.Strings(s.Required)
	sort.Strings(s.IdempotencyTokens)
	sort.Strings(s.Enum)
	return s, nil
}
