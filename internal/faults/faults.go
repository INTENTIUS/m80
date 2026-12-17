// Package faults arms the service errors a client cannot provoke on demand.
//
// InsufficientCapacityException and the token operations' ConflictException
// are in the service model, and nothing observed says what makes AWS raise
// them. So m80 never raises them on its own: they exist only when armed
// through /_m80/inject, which is off unless -enable-injection is given.
package faults

import (
	"net/http"
	"sync"

	"github.com/intentius/m80/internal/api"
)

// Operations that can be armed, and the error each one carries.
const (
	OpRun         = "RunMicrovm"
	OpToken       = "CreateMicrovmAuthToken"
	OpShellToken  = "CreateMicrovmShellAuthToken"
	Capacity      = "InsufficientCapacityException"
	ConflictError = "ConflictException"
)

// Kind returns the error an operation can be armed with, or "" if none.
func Kind(operation string) string {
	switch operation {
	case OpRun:
		return Capacity
	case OpToken, OpShellToken:
		return ConflictError
	}
	return ""
}

// Set holds the armed faults: a count of requests to fail per operation.
type Set struct {
	mu    sync.Mutex
	armed map[string]int
}

func New() *Set { return &Set{armed: map[string]int{}} }

// Arm makes the next count requests of operation fail with its error.
func (s *Set) Arm(operation string, count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.armed[operation] += count
}

func (s *Set) take(operation string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.armed[operation] <= 0 {
		return false
	}
	s.armed[operation]--
	return true
}

// Gate is an api.Server gate. It answers an armed request with the error and
// reports whether it did.
func (s *Set) Gate(operation string, w http.ResponseWriter, r *http.Request) bool {
	kind := Kind(operation)
	if kind == "" || !s.take(operation) {
		return false
	}
	switch kind {
	case Capacity:
		// UNRECORDED: injected-error-bodies — extrapolate
		// The model gives the status (500) and a required message, and no
		// recording shows AWS's wording, so the message is m80's own.
		api.WriteError(w, http.StatusInternalServerError, Capacity, map[string]any{
			"message": "There is insufficient capacity to fulfill the request. Retry the request later.",
		})
	default:
		// The model gives 409 and describes the error as "for unregistered
		// MicroVMs"; the wording and member values are m80's own.
		api.WriteError(w, http.StatusConflict, ConflictError, map[string]any{
			"message":      "MicroVM is not registered: " + r.PathValue("microvmIdentifier"),
			"resourceId":   r.PathValue("microvmIdentifier"),
			"resourceType": "MicroVM",
		})
	}
	return true
}

// Chain runs gates in order and stops at the first that answers.
func Chain(gates ...func(string, http.ResponseWriter, *http.Request) bool) func(string, http.ResponseWriter, *http.Request) bool {
	return func(op string, w http.ResponseWriter, r *http.Request) bool {
		for _, g := range gates {
			if g != nil && g(op, w, r) {
				return true
			}
		}
		return false
	}
}
