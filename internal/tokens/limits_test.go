package tokens

import (
	"testing"

	"github.com/intentius/m80/conformance"
)

// The token request's bounds are written into the handlers' messages. This
// test holds each to the inventory, so a limit AWS moves fails here when
// `modelwatch -update` copies it in. MaxExpirationMinutes is the documented
// ceiling, not a model trait: PositiveInteger has no max.
func TestTokenBoundsAreTheModels(t *testing.T) {
	if min, max := conformance.Range("Lambda Microvms", "PositiveInteger"); min != 1 || max != 0 {
		t.Errorf("expirationInMinutes is PositiveInteger %d..%d; the handler checks 1 and no model max", min, max)
	}
	if min, _ := conformance.Range("Lambda Microvms", "ListOfPortSpecification"); min != 1 {
		t.Errorf("allowedPorts min is %d; the handler checks 1", min)
	}
	min, max := conformance.Range("Lambda Microvms", "PortNumber")
	if validPort(min-1) || !validPort(min) || !validPort(max) || validPort(max+1) {
		t.Errorf("PortNumber is %d..%d; validPort disagrees", min, max)
	}
	if min != 1 || max != 65535 {
		t.Errorf("PortNumber is %d..%d; portConstraint's message says 1 and 65535", min, max)
	}
}
