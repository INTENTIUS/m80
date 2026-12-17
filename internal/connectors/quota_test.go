package connectors

import (
	"net/http"
	"testing"

	"github.com/intentius/m80/internal/limits"
)

// Over the connector limit, the model's NetworkConnectorLimitExceededException.
// A retry of a connector already made is not a new one.
func TestConnectorCountLimit(t *testing.T) {
	h := newHarness(t)
	h.svc.Quota = limits.NewService(h.clk, limits.Config{MaxNetworkConnectors: 1})
	first := createBody("one")
	if rec, _ := h.do("POST", "/2026-04-04/network-connectors", first); rec.Code != http.StatusAccepted {
		t.Fatalf("first: %d", rec.Code)
	}
	if rec, _ := h.do("POST", "/2026-04-04/network-connectors", first); rec.Code != http.StatusAccepted {
		t.Errorf("retry: %d", rec.Code)
	}
	rec, doc := h.do("POST", "/2026-04-04/network-connectors", createBody("two"))
	if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Amzn-Errortype") != "NetworkConnectorLimitExceededException" || doc["Type"] != "User" {
		t.Errorf("second: %d %s %v", rec.Code, rec.Header().Get("X-Amzn-Errortype"), doc)
	}
}
