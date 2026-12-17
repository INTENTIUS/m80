package connectors

import (
	"net/http"
	"strings"
	"testing"
)

const connPath = "/2026-04-04/network-connectors/"

// update changes the subnet, which is a configuration change.
func (h *harness) update(t *testing.T, id, subnet string) map[string]any {
	t.Helper()
	rec, doc := h.do("PUT", connPath+id, createBody("conn", func(b map[string]any) {
		vpc(b)["SubnetIds"] = []any{subnet}
	}))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("update: status %d (%s)", rec.Code, rec.Body.String())
	}
	return doc
}

func TestEveryCreateAndChangingUpdateMakesAVersion(t *testing.T) {
	h := newHarness(t)
	id, doc := h.create(t, "conn")
	arn := doc["Arn"].(string)
	if doc["Version"] != float64(1) || doc["VersionArn"] != arn+":1" {
		t.Errorf("create: Version %v, VersionArn %v", doc["Version"], doc["VersionArn"])
	}
	h.clk.Advance(hop)

	up := h.update(t, id, "subnet-00000000000000009")
	if up["Version"] != float64(2) || up["VersionArn"] != arn+":2" {
		t.Errorf("update: Version %v, VersionArn %v", up["Version"], up["VersionArn"])
	}
	// A no-op update returns the current version and makes none.
	rec, noop := h.do("PUT", connPath+id, createBody("conn", func(b map[string]any) {
		vpc(b)["SubnetIds"] = []any{"subnet-00000000000000009"}
	}))
	if rec.Code != http.StatusAccepted || noop["Version"] != float64(2) {
		t.Errorf("no-op update: status %d, Version %v, want the current 2", rec.Code, noop["Version"])
	}

	// Unqualified Get: Version, LatestVersion and LatestVersionArn, no VersionArn.
	_, got := h.do("GET", connPath+id, nil)
	if got["Version"] != float64(2) || got["LatestVersion"] != float64(2) || got["LatestVersionArn"] != arn+":2" {
		t.Errorf("get: %v", got)
	}
	if _, has := got["VersionArn"]; has {
		t.Error("an unqualified Get carries VersionArn")
	}

	// Summary carries the latest version.
	_, list := h.do("GET", "/2026-04-04/network-connectors", nil)
	item := list["NetworkConnectors"].([]any)[0].(map[string]any)
	if item["LatestVersion"] != float64(2) || item["LatestVersionArn"] != arn+":2" {
		t.Errorf("summary: %v", item)
	}

	_, del := h.do("DELETE", connPath+id, nil)
	if del["Version"] != float64(2) || del["VersionArn"] != arn+":2" {
		t.Errorf("delete: %v", del)
	}
}

func TestGetOfAQualifiedArnReturnsThatVersion(t *testing.T) {
	h := newHarness(t)
	id, doc := h.create(t, "conn")
	arn := doc["Arn"].(string)
	h.clk.Advance(hop)
	h.update(t, id, "subnet-00000000000000009")

	rec, v1 := h.do("GET", connPath+arn+":1", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	subnets := vpc(map[string]any{"Configuration": v1["Configuration"]})["SubnetIds"].([]any)
	if subnets[0] != "subnet-00000000000000001" {
		t.Errorf("version 1 subnets %v, want its own", subnets)
	}
	if v1["Version"] != float64(1) || v1["VersionArn"] != arn+":1" {
		t.Errorf("Version %v, VersionArn %v", v1["Version"], v1["VersionArn"])
	}
	if _, has := v1["LatestVersion"]; has {
		t.Error("a qualified Get carries LatestVersion")
	}

	rec, _ = h.do("GET", connPath+arn+":3", nil)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown version: status %d, want 404", rec.Code)
	}
	for _, bad := range []string{":0", ":01", ":x", ":-1"} {
		if rec, _ = h.do("GET", connPath+arn+bad, nil); rec.Code != http.StatusNotFound {
			t.Errorf("suffix %q: status %d, want 404", bad, rec.Code)
		}
	}
}

func TestListNetworkConnectorVersionsPagesAndFilters(t *testing.T) {
	h := newHarness(t)
	id, doc := h.create(t, "conn")
	arn := doc["Arn"].(string)
	h.clk.Advance(hop)
	h.update(t, id, "subnet-00000000000000002")
	h.update(t, id, "subnet-00000000000000003")

	rec, page := h.do("GET", connPath+id+"/versions?MaxItems=2", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d (%s)", rec.Code, rec.Body.String())
	}
	items := page["NetworkConnectorVersions"].([]any)
	first := items[0].(map[string]any)
	if len(items) != 2 || first["Version"] != float64(1) || first["VersionArn"] != arn+":1" ||
		first["Arn"] != arn || first["Name"] != "conn" || first["State"] != "ACTIVE" {
		t.Fatalf("first page: %v", page)
	}
	next, _ := page["NextMarker"].(string)
	if next == "" {
		t.Fatal("no NextMarker with a version left")
	}
	_, rest := h.do("GET", connPath+id+"/versions?MaxItems=2&Marker="+next, nil)
	last := rest["NetworkConnectorVersions"].([]any)
	if len(last) != 1 || last[0].(map[string]any)["Version"] != float64(3) {
		t.Errorf("second page: %v", rest)
	}
	if _, has := rest["NextMarker"]; has {
		t.Error("NextMarker on the last page")
	}

	// By name, and by the unqualified ARN.
	for _, ident := range []string{"conn", arn} {
		if rec, _ = h.do("GET", connPath+ident+"/versions", nil); rec.Code != http.StatusOK {
			t.Errorf("identifier %q: status %d", ident, rec.Code)
		}
	}
	_, none := h.do("GET", connPath+id+"/versions?State=FAILED", nil)
	if got := none["NetworkConnectorVersions"].([]any); len(got) != 0 {
		t.Errorf("State=FAILED matched %v", got)
	}

	rec, _ = h.do("GET", connPath+arn+":2/versions", nil)
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "InvalidParameterValueException" {
		t.Errorf("a qualified identifier: status %d (%s)", rec.Code, rec.Body.String())
	}
	if rec, _ = h.do("GET", connPath+"nc-missing/versions", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown connector: status %d, want 404", rec.Code)
	}
	if rec, _ = h.do("GET", connPath+id+"/versions?Marker=junk", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("bad marker: status %d, want 400", rec.Code)
	}
}

func TestResolveNamesTheVersionAndItsState(t *testing.T) {
	h := newHarness(t)
	id, doc := h.create(t, "conn")
	arn := doc["Arn"].(string)
	if _, st, ok := h.svc.ResolveConnector(region, arn); !ok || st != StatePending {
		t.Errorf("fresh: state %q found %v, want PENDING", st, ok)
	}
	h.clk.Advance(hop)
	h.update(t, id, "subnet-00000000000000009")
	for _, ident := range []string{arn, arn + ":1", arn + ":2", id, "conn"} {
		if got, st, ok := h.svc.ResolveConnector(region, ident); !ok || got != id || st != StateActive {
			t.Errorf("%s: id %q state %q found %v", ident, got, st, ok)
		}
	}
	if _, _, ok := h.svc.ResolveConnector(region, arn+":3"); ok {
		t.Error("an unknown version resolved")
	}
}

func elasticBody(typ any) func(map[string]any) {
	return func(b map[string]any) { vpc(b)["ElasticIpConfiguration"] = map[string]any{"Type": typ} }
}

func elasticType(doc map[string]any) any {
	e, ok := vpc(map[string]any{"Configuration": doc["Configuration"]})["ElasticIpConfiguration"].(map[string]any)
	if !ok {
		return nil
	}
	return e["Type"]
}

// #110: ElasticIpConfiguration is stored, returned by Get and List's detail,
// and a change to it makes a version.
func TestElasticIpConfigurationRoundTripsAndVersions(t *testing.T) {
	h := newHarness(t)
	rec, doc := h.do("POST", "/2026-04-04/network-connectors", createBody("eip", elasticBody("ServiceManaged")))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create: status %d (%s)", rec.Code, rec.Body.String())
	}
	id := doc["Id"].(string)
	if elasticType(doc) != "ServiceManaged" {
		t.Errorf("create response: %v", doc["Configuration"])
	}
	h.clk.Advance(hop)
	_, got := h.do("GET", connPath+id, nil)
	if elasticType(got) != "ServiceManaged" {
		t.Errorf("get: %v", got["Configuration"])
	}

	// The same configuration again is a no-op.
	_, same := h.do("PUT", connPath+id, createBody("eip", elasticBody("ServiceManaged")))
	if same["Version"] != float64(1) {
		t.Errorf("an unchanged Elastic IP configuration made version %v", same["Version"])
	}
	// Changing it to None makes version 2; version 1 keeps ServiceManaged.
	_, up := h.do("PUT", connPath+id, createBody("eip", elasticBody("None")))
	if up["Version"] != float64(2) || elasticType(up) != "None" {
		t.Errorf("update to None: %v", up)
	}
	_, v1 := h.do("GET", connPath+doc["Arn"].(string)+":1", nil)
	if elasticType(v1) != "ServiceManaged" {
		t.Errorf("version 1: %v", v1["Configuration"])
	}
	// Dropping the member is a change too, and the member is then absent.
	_, bare := h.do("PUT", connPath+id, createBody("eip"))
	if bare["Version"] != float64(3) || elasticType(bare) != nil {
		t.Errorf("update without it: %v", bare)
	}
}

func TestElasticIpConfigurationIsChecked(t *testing.T) {
	h := newHarness(t)
	for name, typ := range map[string]any{"bogus": "Static", "null": nil} {
		rec, _ := h.do("POST", "/2026-04-04/network-connectors", createBody("e-"+name, elasticBody(typ)))
		if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "ValidationException" ||
			!strings.Contains(rec.Body.String(), "elasticIpConfiguration.type") {
			t.Errorf("%s: status %d (%s)", name, rec.Code, rec.Body.String())
		}
	}
}
