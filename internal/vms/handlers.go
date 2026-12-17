package vms

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/paging"
)

// ImageResolver is what vms needs from images. An interface so the two
// packages do not depend on each other's internals.
type ImageResolver interface {
	// RunOn resolves the image and the version a VM would run — the newest
	// built one when version is empty — and calls launch with them while
	// the image cannot change, so it cannot start deleting between the
	// resolution and the VM being published. imageFound is false when the
	// image is unknown, deleting or has nothing built; versionFound is false
	// when a named version is not there to run. launch runs only when both
	// are true.
	// launch also learns the version's architecture, whose memory pool the
	// VM counts against.
	RunOn(region, identifier, version string, launch func(arn, version string, memoryMiB int, architecture string)) (imageFound, versionFound bool)
}

// Quota is the account ceiling RunMicrovm is checked against. The recording
// found the binding limit to be allocated memory rather than VM count: six
// concurrent calls on a fresh account left two VMs running and rejected four.
type Quota interface {
	AllowMemory(currentMiB, wantMiB int) bool
	AllowMicrovm(current int) bool
	// CeilingMiB reports the configured ceiling, for the diagnostic log when
	// a run is rejected. The recorded 402 body names no number.
	CeilingMiB() int
	// AllowArchitectureMemory checks one architecture's memory pool, which
	// is uncapped unless a tester sets it.
	AllowArchitectureMemory(arch string, currentMiB, wantMiB int) bool
	ArchitectureCeilingMiB(arch string) int
}

// Log, when set, receives the diagnostic explaining a quota rejection.
var Log *slog.Logger

func Register(srv *api.Server, svc *Service, images ImageResolver, quota Quota) {
	h := &handlers{svc: svc, images: images, quota: quota}
	srv.Register("RunMicrovm", h.run)
	srv.Register("GetMicrovm", h.get)
	srv.Register("ListMicrovms", h.list)
	srv.Register("SuspendMicrovm", h.suspend)
	srv.Register("ResumeMicrovm", h.resume)
	srv.Register("TerminateMicrovm", h.terminate)
}

type handlers struct {
	svc    *Service
	images ImageResolver
	quota  Quota
}

func decode(r *http.Request, into any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, into)
}

func (h *handlers) lookup(w http.ResponseWriter, r *http.Request) (*VM, bool) {
	region := api.RegionFromRequest(r)
	id := r.PathValue("microvmIdentifier")
	vm, ok := h.svc.Get(region, id)
	if !ok {
		api.WriteError(w, http.StatusNotFound, "ResourceNotFoundException", map[string]any{
			"message":      "MicroVM not found: " + id,
			"resourceId":   nil,
			"resourceType": nil,
		})
		return nil, false
	}
	return vm, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	vm, ok := h.lookup(w, r)
	if !ok {
		return
	}
	api.WriteJSON(w, http.StatusOK, detail(h.svc.Snapshot(vm)))
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	q := r.URL.Query()
	image, version := q.Get("imageIdentifier"), q.Get("imageVersion")
	var matched []VM
	for _, vm := range h.svc.Snapshots(region) {
		// UNRECORDED: list-vm-image-filter — follow-the-model
		// The model's filters list "only MicroVMs running the specified
		// image" and version. m80 takes the image as an ARN or a bare name,
		// as every other image identifier is taken, and answers an image
		// that does not exist with an empty list rather than the not-found
		// the model lists for the operation.
		if (image == "" || imageName(vm.ImageArn) == imageName(image)) && (version == "" || vm.ImageVersion == version) {
			matched = append(matched, vm)
		}
	}
	page, next, perr := paging.Slice(q, paging.Standard, 50, "ListMicrovms|"+region+"|"+image+"|"+version, matched,
		// MicroVMs by start time, then id (list-sort-order).
		func(vm VM) string { return paging.Num(vm.StartedAt.UnixNano()) + vm.ID })
	if perr != nil {
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, vm := range page {
		items = append(items, listItem(vm))
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "nextToken": paging.Next(next)})
}

// mutable resolves the VM and rejects the case the recording pinned down:
// a state change on a terminated VM is a plain 400 ValidationException, not
// either modeled conflict type. Suspend and resume share it. Terminate does
// NOT — see terminate; a second terminate was recorded 2026-08-06 as a plain
// 200, and answering it with this 400 wedged a real consumer's cleanup loop
// (KubeMicroVM v1.0.12, upstream #51) against behaviour AWS never exhibits.
func (h *handlers) mutable(w http.ResponseWriter, r *http.Request) (*VM, bool) {
	vm, ok := h.lookup(w, r)
	if !ok {
		return nil, false
	}
	return vm, true
}

// refuseTerminated answers the recorded 400 when Suspend or Resume found the
// VM terminated, which they check under the same lock as the change.
func refuseTerminated(w http.ResponseWriter, vm *VM, err error) bool {
	if err == nil {
		return false
	}
	api.WriteError(w, http.StatusBadRequest, "ValidationException", map[string]any{
		"message": "The MicroVM " + vm.ID + " has been terminated and its state cannot be changed.",
	})
	return true
}

// Recorded: 200 with an empty object, not the VM. All three mutations answer
// the same way.
func writeAccepted(w http.ResponseWriter) {
	api.WriteJSON(w, http.StatusOK, map[string]any{})
}

func (h *handlers) suspend(w http.ResponseWriter, r *http.Request) {
	vm, ok := h.mutable(w, r)
	if !ok {
		return
	}
	if refuseTerminated(w, vm, h.svc.Suspend(vm)) {
		return
	}
	writeAccepted(w)
}

func (h *handlers) resume(w http.ResponseWriter, r *http.Request) {
	vm, ok := h.mutable(w, r)
	if !ok {
		return
	}
	if refuseTerminated(w, vm, h.svc.Resume(vm)) {
		return
	}
	writeAccepted(w)
}

// terminate is idempotent on a VM that is already terminal, recorded from
// live AWS 2026-08-06: the second DELETE answers 200 with an empty object,
// exactly like the first (fixture lifecycle/terminate-terminated). This is
// the same reasoning unrecorded.md applies to suspend-non-running — a
// reconciler's retry must not be an error — except here it is no longer
// reasoning, it is a recording.
func (h *handlers) terminate(w http.ResponseWriter, r *http.Request) {
	vm, ok := h.lookup(w, r)
	if !ok {
		return
	}
	if snap := h.svc.Snapshot(vm); !snap.Terminal() {
		h.svc.Terminate(vm)
	}
	writeAccepted(w)
}

// detail is the full VM shape, returned identically by Run and Get. It takes
// a snapshot rather than the live VM so a transition cannot change state
// halfway through building the body.
//
// The state marker is deliberately absent: it is m80's own instrumentation,
// read through the per-VM endpoint stub (#12), and putting it on a modeled
// response would be an invented member on the wire.
func detail(vm VM) map[string]any {
	body := map[string]any{
		"egressNetworkConnectors":  connectorsOr(vm.Egress, managedConnector(vm.Region, "INTERNET_EGRESS")),
		"endpoint":                 vm.Endpoint,
		"executionRoleArn":         strOrNil(vm.ExecutionRoleArn),
		"idlePolicy":               idleOrNil(vm.IdlePolicy),
		"imageArn":                 vm.ImageArn,
		"imageVersion":             vm.ImageVersion,
		"ingressNetworkConnectors": connectorsOr(vm.Ingress, managedConnector(vm.Region, "HTTP_INGRESS")),
		"maximumDurationInSeconds": vm.MaximumDurationSeconds,
		"microvmId":                vm.ID,
		"startedAt":                epoch(vm.StartedAt),
		"state":                    vm.State,
		"stateReason":              strOrNil(vm.StateReason),
		"terminatedAt":             nil,
		"terminationReasonCode":    nil,
	}
	if vm.TerminatedAt != nil {
		body["terminatedAt"] = epoch(*vm.TerminatedAt)
	}
	// No recorded response carries kmsKeyIdentifier, and none of those runs
	// sent one, so it appears only on a VM that was given one.
	if vm.KmsKeyIdentifier != nil {
		body["kmsKeyIdentifier"] = *vm.KmsKeyIdentifier
	}
	return body
}

// connectorsOr is the connectors a VM was run with, or the managed default
// every recorded VM run without any reports.
//
// UNRECORDED: run-request-echo — follow-the-model
// Connectors, executionRoleArn, kmsKeyIdentifier and maximumDurationInSeconds
// come back as the request sent them: the response members are the model's
// record of what the VM was run with. Whether the service adds its managed
// default beside connectors the caller named was never recorded, so it does
// not; the default appears only when the caller named none.
func connectorsOr(given []string, managed string) []any {
	if len(given) == 0 {
		return []any{managed}
	}
	out := make([]any, len(given))
	for i, c := range given {
		out[i] = c
	}
	return out
}

// listItem is a summary: five members, not the full detail.
func listItem(vm VM) map[string]any {
	return map[string]any{
		"imageArn":     vm.ImageArn,
		"imageVersion": vm.ImageVersion,
		"microvmId":    vm.ID,
		"startedAt":    epoch(vm.StartedAt),
		"state":        vm.State,
	}
}

func idleOrNil(p *IdlePolicy) any {
	if p == nil {
		return nil
	}
	out := map[string]any{"autoResumeEnabled": p.AutoResumeEnabled}
	if p.MaxIdleDurationSeconds != nil {
		out["maxIdleDurationSeconds"] = *p.MaxIdleDurationSeconds
	}
	if p.SuspendedDurationSeconds != nil {
		out["suspendedDurationSeconds"] = *p.SuspendedDurationSeconds
	}
	return out
}

func managedConnector(region, kind string) string {
	return "arn:aws:lambda:" + region + ":aws:network-connector:aws-network-connector:" + kind
}

func strOrNil(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func epoch(t interface{ UnixNano() int64 }) float64 {
	return float64(t.UnixNano()) / 1e9
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("vms: no entropy: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return strings.Join([]string{h[0:8], h[8:12], h[12:16], h[16:20], h[20:32]}, "-")
}

// imageName is the resource name of an image ARN, or the input when it is a
// bare name.
func imageName(identifier string) string {
	if i := strings.LastIndex(identifier, ":microvm-image:"); i >= 0 {
		return identifier[i+len(":microvm-image:"):]
	}
	return identifier
}
