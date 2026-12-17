package faults

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func fire(s *Set, op string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/x", nil)
	req.SetPathValue("microvmIdentifier", "vm-1")
	if !s.Gate(op, rec, req) {
		rec.Code = 0
	}
	return rec
}

func TestCapacityOnRun(t *testing.T) {
	s := New()
	if fire(s, OpRun).Code != 0 {
		t.Fatal("unarmed gate answered")
	}
	s.Arm(OpRun, 1)
	rec := fire(s, OpRun)
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("X-Amzn-Errortype") != Capacity {
		t.Fatalf("got %d %s", rec.Code, rec.Header().Get("X-Amzn-Errortype"))
	}
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["message"] == "" {
		t.Error("message is required by the model")
	}
	if fire(s, OpRun).Code != 0 {
		t.Error("a count of one fired twice")
	}
}

func TestConflictOnBothTokenOperations(t *testing.T) {
	s := New()
	s.Arm(OpToken, 2)
	s.Arm(OpShellToken, 1)
	for _, op := range []string{OpToken, OpToken, OpShellToken} {
		rec := fire(s, op)
		if rec.Code != http.StatusConflict || rec.Header().Get("X-Amzn-Errortype") != ConflictError {
			t.Fatalf("%s: got %d %s", op, rec.Code, rec.Header().Get("X-Amzn-Errortype"))
		}
	}
	if fire(s, OpToken).Code != 0 || fire(s, OpShellToken).Code != 0 {
		t.Error("fired past the armed count")
	}
}

func TestOtherOperationsUntouched(t *testing.T) {
	s := New()
	s.Arm(OpRun, 1)
	if fire(s, "GetMicrovm").Code != 0 {
		t.Error("armed RunMicrovm answered GetMicrovm")
	}
}
