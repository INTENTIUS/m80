package images

import (
	"net/http"
	"testing"

	"github.com/intentius/m80/internal/limits"
)

func quotaHarness(t *testing.T, cfg limits.Config) *harness {
	h := newHarness(t, nil)
	h.svc.Quotas = limits.NewService(h.clk, cfg)
	return h
}

func assert402(t *testing.T, what string, rec interface{ Result() *http.Response }, doc map[string]any, message string) {
	t.Helper()
	res := rec.Result()
	if res.StatusCode != http.StatusPaymentRequired || res.Header.Get("X-Amzn-Errortype") != "ServiceQuotaExceededException" {
		t.Fatalf("%s: %d %s", what, res.StatusCode, res.Header.Get("X-Amzn-Errortype"))
	}
	if doc["message"] != message {
		t.Errorf("%s: message %v", what, doc["message"])
	}
}

func TestImagesQuota(t *testing.T) {
	h := quotaHarness(t, limits.Config{MaxImages: 1})
	h.createImage(t, "one")
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", createBody("two"))
	assert402(t, "second image", rec, doc, limits.ImagesQuotaMessage)
}

func TestVersionsPerImageQuota(t *testing.T) {
	h := quotaHarness(t, limits.Config{MaxImageVersions: 2})
	arn := h.createImage(t, "img")
	h.settle()
	if rec, _ := h.do("PUT", "/2025-09-09/microvm-images/"+arn, createBody("img")); rec.Code != http.StatusOK {
		t.Fatalf("second version: %d", rec.Code)
	}
	h.settle()
	rec, doc := h.do("PUT", "/2025-09-09/microvm-images/"+arn, createBody("img"))
	assert402(t, "third version", rec, doc, limits.VersionsQuotaMessage)
}

func TestConcurrentBuildsQuota(t *testing.T) {
	h := quotaHarness(t, limits.Config{MaxConcurrentBuilds: 1})
	h.createImage(t, "one")
	rec, doc := h.do("POST", "/2025-09-09/microvm-images", createBody("two"))
	assert402(t, "second build", rec, doc, limits.BuildsQuotaMessage)
	h.settle()
	h.createImage(t, "two")
}
