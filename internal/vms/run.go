package vms

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/intentius/m80/conformance"
	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/limits"
)

// ConnectorResolver is what vms needs from connectors: does a network
// connector the caller named exist, and what state is the version it names
// in (a version-qualified ARN names that version, any other the latest).
// The id it returns is what a VM records, so connectors can ask which of
// its connectors a VM still uses.
type ConnectorResolver interface {
	ResolveConnector(region, identifier string) (id, state string, found bool)
	// ConnectorARN is the ARN the not-found message names, built from
	// whatever identifier arrived, as the recorded connector not-found does.
	ConnectorARN(region, identifier string) string
}

// runRequest is every member of the model's RunMicrovmRequest.
type runRequest struct {
	ImageIdentifier          *string         `json:"imageIdentifier"`
	ImageVersion             *string         `json:"imageVersion"`
	ExecutionRoleArn         *string         `json:"executionRoleArn"`
	IdlePolicy               *idleRequest    `json:"idlePolicy"`
	Logging                  json.RawMessage `json:"logging"`
	KmsKeyIdentifier         *string         `json:"kmsKeyIdentifier"`
	RunHookPayload           *string         `json:"runHookPayload"`
	MaximumDurationInSeconds *int            `json:"maximumDurationInSeconds"`
	ClientToken              *string         `json:"clientToken"`
	IngressNetworkConnectors []string        `json:"ingressNetworkConnectors"`
	EgressNetworkConnectors  []string        `json:"egressNetworkConnectors"`
}

type idleRequest struct {
	AutoResumeEnabled        *bool `json:"autoResumeEnabled"`
	MaxIdleDurationSeconds   *int  `json:"maxIdleDurationSeconds"`
	SuspendedDurationSeconds *int  `json:"suspendedDurationSeconds"`
}

// Patterns from the model's shapes. The service matches the whole value.
var (
	versionPattern = `[^\s]+`
	rolePattern    = `arn:aws[a-z\-]*:iam::[0-9]{12}:role/?[a-zA-Z_0-9+=,.@\-_/]+`
	kmsPattern     = `(arn:aws[a-z-]*:kms:[a-z0-9-]+:[0-9]{12}:(key|alias)/[a-zA-Z0-9:/_-]+|alias/[a-zA-Z0-9:/_-]+|[a-zA-Z0-9-]+)`

	versionRe = regexp.MustCompile(`^(?:` + versionPattern + `)$`)
	roleRe    = regexp.MustCompile(`^(?:` + rolePattern + `)$`)
	kmsRe     = regexp.MustCompile(`^(?:` + kmsPattern + `)$`)
)

// validationError answers in the service's constraint-layer format: the
// failures counted and joined with "; ". Clients log these verbatim, so the
// wording is part of the contract.
func validationError(w http.ResponseWriter, failures []string) {
	noun := "validation errors"
	if len(failures) == 1 {
		noun = "validation error"
	}
	api.WriteError(w, http.StatusBadRequest, "ValidationException", map[string]any{
		"message": fmt.Sprintf("%d %s detected: %s", len(failures), noun, strings.Join(failures, "; ")),
	})
}

func nullFailure(path string) string {
	return "Value null at '" + path + "' failed to satisfy constraint: Member must not be null"
}

// constraints checks a request against the model's traits — required
// members, string lengths and patterns, integer ranges, list lengths — and
// returns every failure, the way the constraint layer in front of the service
// reports them all at once.
func (req *runRequest) constraints() []string {
	var f []string
	str := func(path string, v *string, min, max int, pattern string, re *regexp.Regexp, sensitive bool) {
		if v == nil {
			return
		}
		value := "Value '" + *v + "' at '" + path + "'"
		if sensitive {
			value = "Value at '" + path + "'"
		}
		n := len([]rune(*v))
		switch {
		case n < min:
			f = append(f, value+" failed to satisfy constraint: Member must have length greater than or equal to "+strconv.Itoa(min))
		case n > max:
			f = append(f, value+" failed to satisfy constraint: Member must have length less than or equal to "+strconv.Itoa(max))
		case re != nil && !re.MatchString(*v):
			f = append(f, value+" failed to satisfy constraint: Member must satisfy regular expression pattern: "+pattern)
		}
	}
	num := func(path string, v *int, min, max int) {
		if v == nil {
			return
		}
		value := "Value " + strconv.Itoa(*v) + " at '" + path + "'"
		if *v < min {
			f = append(f, value+" failed to satisfy constraint: Member must have value greater than or equal to "+strconv.Itoa(min))
		} else if max > 0 && *v > max {
			f = append(f, value+" failed to satisfy constraint: Member must have value less than or equal to "+strconv.Itoa(max))
		}
	}
	list := func(path string, v []string) {
		if len(v) > maxConnectors {
			f = append(f, "Value '["+strings.Join(v, ", ")+"]' at '"+path+
				"' failed to satisfy constraint: Member must have length less than or equal to "+strconv.Itoa(maxConnectors))
		}
	}

	// UNRECORDED: run-constraints — follow-the-model
	// Every bound below is a trait on RunMicrovmRequest's shapes. Only the
	// null failures were seen on the live service; the length, range and
	// pattern wording is the constraint layer's standard form as recorded on
	// other operations, and the order of mixed failures follows the model's
	// members, imageIdentifier first.
	if req.ImageIdentifier == nil {
		f = append(f, nullFailure("imageIdentifier"))
	}
	str("imageIdentifier", req.ImageIdentifier, imageIDLen.min, imageIDLen.max, "", nil, false)
	list("ingressNetworkConnectors", req.IngressNetworkConnectors)
	list("egressNetworkConnectors", req.EgressNetworkConnectors)
	str("imageVersion", req.ImageVersion, versionLen.min, versionLen.max, versionPattern, versionRe, false)
	str("executionRoleArn", req.ExecutionRoleArn, roleLen.min, roleLen.max, rolePattern, roleRe, false)
	if p := req.IdlePolicy; p != nil {
		// UNRECORDED: idle-policy-required — follow-the-model
		// idlePolicy is optional, and when present the model's IdlePolicy
		// marks all three members required. A missing autoResumeEnabled was
		// recorded on its own; the live service answered the two missing
		// durations together, in this order, in the wording below. Where
		// autoResumeEnabled falls among them was never seen, so it follows
		// the model's required list, which also puts it last.
		if p.MaxIdleDurationSeconds == nil {
			f = append(f, nullFailure("idlePolicy.maxIdleDurationSeconds"))
		}
		if p.SuspendedDurationSeconds == nil {
			f = append(f, nullFailure("idlePolicy.suspendedDurationSeconds"))
		}
		if p.AutoResumeEnabled == nil {
			f = append(f, nullFailure("idlePolicy.autoResumeEnabled"))
		}
		num("idlePolicy.maxIdleDurationSeconds", p.MaxIdleDurationSeconds, idleRange.min, idleRange.max)
		num("idlePolicy.suspendedDurationSeconds", p.SuspendedDurationSeconds, suspendedRange.min, suspendedRange.max)
	}
	str("kmsKeyIdentifier", req.KmsKeyIdentifier, kmsLen.min, kmsLen.max, kmsPattern, kmsRe, false)
	// The member's documentation says 16,384 bytes; the trait the
	// constraint layer is built from says 4096, and the trait is what runs.
	str("runHookPayload", req.RunHookPayload, payloadLen.min, payloadLen.max, "", nil, true)
	num("maximumDurationInSeconds", req.MaximumDurationInSeconds, durationRange.min, durationRange.max)
	str("clientToken", req.ClientToken, tokenLen.min, tokenLen.max, "", nil, false)
	return f
}

// The model's bounds on RunMicrovmRequest, read from the embedded inventory
// so a limit AWS moves reaches m80 with `modelwatch -update` and no constant
// to edit. A max of 0 is a shape with only a min.
var (
	// maxConnectors is NetworkConnectorList's max length, for both directions.
	_, maxConnectors = model("NetworkConnectorList")

	imageIDLen     = span(model("MicrovmImageIdentifier"))
	versionLen     = span(model("Version"))
	roleLen        = span(model("RoleArn"))
	idleRange      = span(model("IdlePolicyMaxIdleDurationSecondsInteger"))
	suspendedRange = span(model("IdlePolicySuspendedDurationSecondsInteger"))
	kmsLen         = span(model("KmsKeyIdentifier"))
	payloadLen     = span(model("RunHookPayload"))
	durationRange  = span(model("RunMicrovmRequestMaximumDurationInSecondsInteger"))
	tokenLen       = span(model("RunMicrovmRequestClientTokenString"))
)

// bounds is one shape's min and max.
type bounds struct{ min, max int }

func model(shape string) (min, max int) { return conformance.Range("Lambda Microvms", shape) }

func span(min, max int) bounds { return bounds{min, max} }

// isManagedConnector reports whether an identifier names one of the
// service-owned connectors — arn:aws:lambda:<region>:aws:network-connector:
// aws-network-connector:<NAME>. Their set is not in the model: two were
// recorded on VMs (INTERNET_EGRESS, HTTP_INGRESS), and consumers name others
// (ALL_INGRESS, SHELL_INGRESS, NO_INGRESS), so any name is accepted.
func isManagedConnector(identifier string) bool {
	parts := strings.Split(identifier, ":")
	return len(parts) == 8 && parts[0] == "arn" && parts[2] == "lambda" &&
		parts[4] == "aws" && parts[5] == "network-connector" &&
		parts[6] == "aws-network-connector" && parts[7] != ""
}

func notFound(w http.ResponseWriter, message string) {
	api.WriteError(w, http.StatusNotFound, "ResourceNotFoundException", map[string]any{
		"message":      message,
		"resourceId":   nil,
		"resourceType": nil,
	})
}

func (h *handlers) run(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	var req runRequest
	if err := decode(r, &req); err != nil {
		api.WriteError(w, http.StatusBadRequest, "ValidationException",
			map[string]any{"message": "Invalid request body"})
		return
	}
	if failures := req.constraints(); len(failures) > 0 {
		validationError(w, failures)
		return
	}

	// UNRECORDED: run-client-token — follow-the-model
	// clientToken is the model's idempotency token: a retry carrying one this
	// region has seen answers with the VM the first call made, and makes no
	// second one. The parameters of the retry are not compared with the
	// first; what the service answers when they differ was never seen.
	token := ""
	if req.ClientToken != nil {
		token = *req.ClientToken
		if vm, ok := h.svc.ByClientToken(region, token); ok {
			api.WriteJSON(w, http.StatusOK, detail(h.svc.Snapshot(vm)))
			return
		}
	}

	spec := Spec{
		ExecutionRoleArn: req.ExecutionRoleArn,
		KmsKeyIdentifier: req.KmsKeyIdentifier,
		RunHookPayload:   req.RunHookPayload,
		Logging:          append(json.RawMessage(nil), req.Logging...),
		ClientToken:      token,
		Ingress:          append([]string(nil), req.IngressNetworkConnectors...),
		Egress:           append([]string(nil), req.EgressNetworkConnectors...),
	}
	if req.MaximumDurationInSeconds != nil {
		spec.MaximumDurationSeconds = *req.MaximumDurationInSeconds
	}
	if p := req.IdlePolicy; p != nil {
		spec.IdlePolicy = &IdlePolicy{
			AutoResumeEnabled:        *p.AutoResumeEnabled,
			MaxIdleDurationSeconds:   p.MaxIdleDurationSeconds,
			SuspendedDurationSeconds: p.SuspendedDurationSeconds,
		}
	}
	identifier := *req.ImageIdentifier
	version := ""
	if req.ImageVersion != nil {
		version = *req.ImageVersion
	}

	// The image is resolved, the account ceiling checked and the VM published
	// as one step: images holds its lock across launch, and RunWithin holds
	// the vms lock across the quota check and the publish (#70).
	// Connectors are resolved after the image, so a missing image keeps its
	// recorded answer whatever else is wrong; they need no lock of their own
	// held, since deleting a connector does not wait for its VMs.
	var vm *VM
	var runErr error
	missingConnector, inactiveConnector, inactiveState := "", "", ""
	imageFound, versionFound := h.images.RunOn(region, identifier, version, func(arn, version string, memoryMiB int, arch string) {
		ids, missing, inactive, state := h.resolveConnectors(region, req.IngressNetworkConnectors, req.EgressNetworkConnectors)
		if missing != "" {
			missingConnector = missing
			return
		}
		if inactive != "" {
			inactiveConnector, inactiveState = inactive, state
			return
		}
		spec.ImageArn, spec.ImageVersion, spec.MemoryMiB, spec.Architecture = arn, version, memoryMiB, arch
		spec.ConnectorIDs = ids
		vm, runErr = h.svc.RunWithin(region, spec, h.quota)
	})
	switch {
	case !imageFound:
		// Recorded: RunMicrovm reports the missing *version*, not the missing
		// image, even when the image itself does not exist. It reads as the
		// service resolving an image to a runnable version and failing at the
		// second step regardless of which one was really absent.
		notFound(w, "No active version found for MicroVM image "+identifier)
		return
	case !versionFound:
		// UNRECORDED: run-missing-version — reuse-recorded
		// A version the image does not have, or has not built. The
		// recorded GetMicrovmImageVersion not-found names both the image
		// and the version, and is reused rather than a new string coined.
		notFound(w, "MicroVMImage not found for MicroVMImage: "+identifier+", Version: "+version)
		return
	}
	if missingConnector != "" {
		// UNRECORDED: run-missing-connector — reuse-recorded
		// A connector that does not exist. The recorded connector not-found
		// wording is reused, in this family's lowercase message with
		// resourceId and resourceType, as every Lambda Microvms not-found
		// carries them.
		notFound(w, "Network connector not found for: "+h.svc.Connectors.ConnectorARN(region, missingConnector))
		return
	}
	if inactiveConnector != "" {
		// UNRECORDED: run-connector-not-active — follow-the-guide
		// A connector, or the pinned version of one, that is not ACTIVE. The
		// developer guide: "A connector must be in ACTIVE state before you can
		// reference it in run-microvm." RunMicrovm's model lists
		// ConflictException for a state conflict and no connector-specific
		// error, so it is 409 ConflictException, with the connector as
		// resourceId. The message wording is m80's.
		api.WriteError(w, http.StatusConflict, "ConflictException", map[string]any{
			"message":      "Network connector " + h.svc.Connectors.ConnectorARN(region, inactiveConnector) + " is " + inactiveState + "; it must be ACTIVE to run a MicroVM",
			"resourceId":   inactiveConnector,
			"resourceType": "NetworkConnector",
		})
		return
	}
	var qe *QuotaError
	if errors.As(runErr, &qe) {
		if qe.Architecture != "" {
			// UNRECORDED: architecture-memory-pool — reuse-recorded
			// A run over one architecture's pool was never recorded. It
			// gets the recorded 402 for the account's memory, whose
			// message names no architecture.
			limits.ExplainArchitectureQuota(Log, qe.Architecture, qe.AllocatedMiB, qe.WantMiB,
				h.quota.ArchitectureCeilingMiB(qe.Architecture))
		} else {
			limits.ExplainQuota(Log, qe.AllocatedMiB, qe.WantMiB, h.quota.CeilingMiB())
		}
		limits.WriteQuotaExceeded(w, "")
		return
	}
	api.WriteJSON(w, http.StatusOK, detail(h.svc.Snapshot(vm)))
}

// resolveConnectors checks every connector the request names exists and is
// ACTIVE, and returns the ids of the caller's own ones for the VM to record.
// Otherwise it returns the first identifier that names nothing, or the first
// that is not ACTIVE with its state. Managed connectors belong to the service
// and are always there.
func (h *handlers) resolveConnectors(region string, lists ...[]string) (ids []string, missing, inactive, state string) {
	for _, list := range lists {
		for _, identifier := range list {
			if isManagedConnector(identifier) || h.svc.Connectors == nil {
				continue
			}
			id, st, ok := h.svc.Connectors.ResolveConnector(region, identifier)
			if !ok {
				return nil, identifier, "", ""
			}
			if st != "ACTIVE" {
				return nil, "", identifier, st
			}
			ids = append(ids, id)
		}
	}
	return ids, "", "", ""
}
