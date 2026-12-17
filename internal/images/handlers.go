package images

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/limits"
	"github.com/intentius/m80/internal/managedimages"
	"github.com/intentius/m80/internal/paging"
)

// maxResultsLimit is the model's upper bound on maxResults for every
// MicroVMs List operation.
const maxResultsLimit = 50

// VMChecker reports whether any VM is running off an image. Images refuses to
// delete over one, recorded as
// 400 "Cannot delete microvm image with running microvms." VMs land in #10,
// so this is an interface: images does not import them, and until #10 wires a
// real one the nil checker means no VMs exist.
type VMChecker interface {
	HasRunningVMs(region, imageArn string) bool
	// HasRunningVMsOn is HasRunningVMs for one version of the image.
	HasRunningVMsOn(region, imageArn, version string) bool
}

type noVMs struct{}

func (noVMs) HasRunningVMs(string, string) bool           { return false }
func (noVMs) HasRunningVMsOn(string, string, string) bool { return false }

// Register wires every image, version, and build operation.
func Register(srv *api.Server, svc *Service, vms VMChecker) {
	if vms == nil {
		vms = noVMs{}
	}
	h := &handlers{svc: svc, vms: vms}

	srv.Register("CreateMicrovmImage", h.create)
	srv.Register("GetMicrovmImage", h.get)
	srv.Register("ListMicrovmImages", h.list)
	srv.Register("UpdateMicrovmImage", h.update)
	srv.Register("DeleteMicrovmImage", h.delete)

	srv.Register("GetMicrovmImageVersion", h.getVersion)
	srv.Register("ListMicrovmImageVersions", h.listVersions)
	srv.Register("UpdateMicrovmImageVersion", h.updateVersion)
	srv.Register("DeleteMicrovmImageVersion", h.deleteVersion)

	srv.Register("ListMicrovmImageBuilds", h.listBuilds)
	srv.Register("GetMicrovmImageBuild", h.getBuild)
}

type handlers struct {
	svc *Service
	vms VMChecker
}

type createRequest struct {
	Name         *string `json:"name"`
	BaseImageArn *string `json:"baseImageArn"`
	BuildRoleArn *string `json:"buildRoleArn"`
	Description  *string `json:"description"`
	CodeArtifact *struct {
		URI string `json:"uri"`
	} `json:"codeArtifact"`
	Resources []struct {
		MinimumMemoryInMiB *int `json:"minimumMemoryInMiB"`
	} `json:"resources"`
	CPUConfigurations []struct {
		Architecture *string `json:"architecture"`
	} `json:"cpuConfigurations"`
}

// UNRECORDED: cpu-architecture-invalid — extrapolate
//
// architectures validates cpuConfigurations against the model's
// CpuConfiguration (architecture required) and Architecture enum. It returns
// the architectures, nil when the member was absent, and one failure per bad
// entry in the service's validation-message form, with the list path
// 1-indexed as the service writes list members.
func (req *createRequest) architectures() ([]string, []string) {
	if req.CPUConfigurations == nil {
		return nil, nil
	}
	archs := make([]string, 0, len(req.CPUConfigurations))
	var failures []string
	for i, c := range req.CPUConfigurations {
		path := fmt.Sprintf("cpuConfigurations.%d.member.architecture", i+1)
		switch {
		case c.Architecture == nil:
			failures = append(failures, fmt.Sprintf(
				"Value null at '%s' failed to satisfy constraint: Member must not be null", path))
		case !validArchitecture(*c.Architecture):
			failures = append(failures, fmt.Sprintf(
				"Value '%s' at '%s' failed to satisfy constraint: Member must satisfy enum value set: [%s]",
				*c.Architecture, path, strings.Join(Architectures, ", ")))
		default:
			archs = append(archs, *c.Architecture)
		}
	}
	return archs, failures
}

func validArchitecture(a string) bool {
	for _, known := range Architectures {
		if a == known {
			return true
		}
	}
	return false
}

func decode(r *http.Request, into any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	return json.Unmarshal(raw, into)
}

// validationError reproduces the service's message format, which counts the
// failures and names each member's path. Clients log these verbatim, so the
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

func notFound(w http.ResponseWriter, message string) {
	api.WriteError(w, http.StatusNotFound, "ResourceNotFoundException", map[string]any{
		"message":      message,
		"resourceId":   nil,
		"resourceType": nil,
	})
}

func badRequest(w http.ResponseWriter, message string) {
	api.WriteError(w, http.StatusBadRequest, "ValidationException", map[string]any{
		"message": message,
	})
}

func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	var req createRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, "Invalid request body")
		return
	}

	// Required-member failures are reported together and in the recorded
	// order: baseImageArn, codeArtifact, buildRoleArn. A client fixing them
	// one round-trip at a time is a worse experience than the real service.
	var failures []string
	if req.BaseImageArn == nil {
		failures = append(failures, "Value null at 'baseImageArn' failed to satisfy constraint: Member must not be null")
	}
	if req.CodeArtifact == nil {
		failures = append(failures, "Value null at 'codeArtifact' failed to satisfy constraint: Member must not be null")
	}
	if req.BuildRoleArn == nil {
		failures = append(failures, "Value null at 'buildRoleArn' failed to satisfy constraint: Member must not be null")
	}
	if req.Name != nil && !namePattern.MatchString(*req.Name) {
		failures = append(failures, fmt.Sprintf(
			"Value '%s' at 'name' failed to satisfy constraint: Member must satisfy regular expression pattern: %s",
			*req.Name, namePatternSource))
	}
	archs, archFailures := req.architectures()
	failures = append(failures, archFailures...)
	if len(failures) > 0 {
		validationError(w, failures)
		return
	}
	if req.Name == nil {
		validationError(w, []string{"Value null at 'name' failed to satisfy constraint: Member must not be null"})
		return
	}

	// A build is a snapshot create, so the concurrent-snapshot cap applies
	// here. Off unless a tester arms it. Checked here so a throttle keeps its
	// place ahead of the memory and base-image errors, and again inside
	// Create under the lock that publishes the image, so two concurrent
	// creates cannot both pass a cap only one fits under.
	if q := h.svc.SnapshotQuota; q != nil {
		if !q.AllowSnapshotCreate(h.svc.BuildsInFlight(api.RegionFromRequest(r))) {
			limits.WriteSnapshotThrottle(w, 5)
			return
		}
	}

	memory := DefaultMemoryMiB
	if len(req.Resources) > 0 && req.Resources[0].MinimumMemoryInMiB != nil {
		memory = *req.Resources[0].MinimumMemoryInMiB
		if !validTier(memory) {
			badRequest(w, fmt.Sprintf(
				"Value '%d' at 'resources.minimumMemoryInMiB' failed to satisfy constraint: Member must be one of %v",
				memory, MemoryTiers))
			return
		}
	}

	if !managedimages.Has(region, *req.BaseImageArn) {
		badRequest(w, "Invalid base image ARN: "+*req.BaseImageArn)
		return
	}

	img, err := h.svc.Create(region, *req.Name, Spec{
		BaseImageArn:     *req.BaseImageArn,
		BuildRoleArn:     *req.BuildRoleArn,
		CodeURI:          req.CodeArtifact.URI,
		Description:      req.Description,
		MemoryMiB:        memory,
		CPUArchitectures: archs,
	})
	switch err {
	case nil:
	case ErrSnapshotQuota:
		limits.WriteSnapshotThrottle(w, 5)
		return
	case ErrImageExists:
		badRequest(w, "MicroVM image already exists: "+*req.Name)
		return
	default:
		panic("images: unexpected create error: " + err.Error())
	}
	api.WriteJSON(w, http.StatusCreated, createDetail(img))
}

func validTier(m int) bool {
	for _, t := range MemoryTiers {
		if t == m {
			return true
		}
	}
	return false
}

// lookup resolves the image in the path. The *Image is live service state,
// for passing back to the Service's methods; render only from a Snapshot.
func (h *handlers) lookup(w http.ResponseWriter, r *http.Request) (*Image, string, bool) {
	region := api.RegionFromRequest(r)
	identifier := r.PathValue("imageIdentifier")
	img, ok := h.svc.Get(region, identifier)
	if !ok {
		notFound(w, "MicroVMImage not found for MicroVMImageID: "+identifier)
		return nil, region, false
	}
	return img, region, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	img, _, ok := h.lookup(w, r)
	if !ok {
		return
	}
	api.WriteJSON(w, http.StatusOK, summary(h.svc.Snapshot(img)))
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	q := r.URL.Query()
	filter := q.Get("nameFilter")
	var matched []*Image
	for _, img := range h.svc.Snapshots(region) {
		// UNRECORDED: list-name-filter — follow-the-model
		// The model says the filter "filters images whose name contains the
		// specified string". Case-sensitivity was never recorded; m80 matches
		// the substring exactly.
		if strings.Contains(img.Name, filter) {
			matched = append(matched, img)
		}
	}
	page, next, perr := paging.Slice(q, paging.Standard, maxResultsLimit, "ListMicrovmImages|"+region+"|"+filter, matched)
	if perr != nil {
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, img := range page {
		items = append(items, listItem(img))
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "nextToken": paging.Next(next)})
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	img, region, ok := h.lookup(w, r)
	if !ok {
		return
	}
	var req createRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, "Invalid request body")
		return
	}

	// PUT is a full replace, recorded: omitting a required member is a
	// per-member validation error, not a merge with what is stored.
	var failures []string
	if req.BaseImageArn == nil {
		failures = append(failures, "Value null at 'baseImageArn' failed to satisfy constraint: Member must not be null")
	}
	if req.CodeArtifact == nil {
		failures = append(failures, "Value null at 'codeArtifact' failed to satisfy constraint: Member must not be null")
	}
	if req.BuildRoleArn == nil {
		failures = append(failures, "Value null at 'buildRoleArn' failed to satisfy constraint: Member must not be null")
	}
	archs, archFailures := req.architectures()
	failures = append(failures, archFailures...)
	if len(failures) > 0 {
		validationError(w, failures)
		return
	}
	if !managedimages.Has(region, *req.BaseImageArn) {
		badRequest(w, "Invalid base image ARN: "+*req.BaseImageArn)
		return
	}

	memory := DefaultMemoryMiB
	if len(req.Resources) > 0 && req.Resources[0].MinimumMemoryInMiB != nil {
		memory = *req.Resources[0].MinimumMemoryInMiB
		if !validTier(memory) {
			badRequest(w, fmt.Sprintf(
				"Value '%d' at 'resources.minimumMemoryInMiB' failed to satisfy constraint: Member must be one of %v",
				memory, MemoryTiers))
			return
		}
	}

	snap, err := h.svc.Update(img, Spec{
		BaseImageArn:     *req.BaseImageArn,
		BuildRoleArn:     *req.BuildRoleArn,
		CodeURI:          req.CodeArtifact.URI,
		Description:      req.Description,
		MemoryMiB:        memory,
		CPUArchitectures: archs,
	})
	switch err {
	case nil:
	case ErrImageDeleting:
		// UNRECORDED: update-deleting-image — extrapolate
		// An update to an image already draining was never recorded. It is
		// refused in the form recorded for a delete the image's state does
		// not allow, naming the operation that was asked for.
		badRequest(w, "Cannot update MicroVM image in its current state: "+StateDeleting)
		return
	case ErrSnapshotQuota:
		limits.WriteSnapshotThrottle(w, 5)
		return
	default:
		panic("images: unexpected update error: " + err.Error())
	}
	api.WriteJSON(w, http.StatusOK, detail(snap))
}

func (h *handlers) delete(w http.ResponseWriter, r *http.Request) {
	img, region, ok := h.lookup(w, r)
	if !ok {
		return
	}
	arn := imageARN(region, img.Name)
	state, err := h.svc.Delete(img, func() bool { return h.vms.HasRunningVMs(region, arn) })
	switch err {
	case nil:
	case ErrImageInUse:
		badRequest(w, "Cannot delete microvm image with running microvms.")
		return
	default:
		badRequest(w, "Cannot delete MicroVM image in its current state: "+state)
		return
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"imageIdentifier": imageARN(region, img.Name),
		"state":           StateDeleting,
	})
}

// lookupVersion resolves an image and one of its versions. It returns the
// live image, for the Service's methods, and a snapshot of it with the
// version taken from that snapshot, for rendering. A missing image
// reports the version-flavoured message rather than the image one — recorded:
// the version endpoints answer in terms of the version regardless of which
// half was actually absent, so this cannot delegate its miss to lookup.
func (h *handlers) lookupVersion(w http.ResponseWriter, r *http.Request) (live, snap *Image, v *Version, region string, ok bool) {
	region = api.RegionFromRequest(r)
	identifier := r.PathValue("imageIdentifier")
	version := r.PathValue("imageVersion")

	notFoundVersion := func(imageRef string) {
		notFound(w, fmt.Sprintf("MicroVMImage not found for MicroVMImage: %s, Version: %s",
			imageRef, version))
	}

	live, ok = h.svc.Get(region, identifier)
	if !ok {
		notFoundVersion(identifier)
		return nil, nil, nil, region, false
	}
	snap = h.svc.Snapshot(live)
	v, ok = snap.Version(version)
	if !ok {
		notFoundVersion(imageARN(region, snap.Name))
		return nil, nil, nil, region, false
	}
	return live, snap, v, region, true
}

// versionGone answers a version that a concurrent delete removed between the
// lookup and the change, exactly as lookupVersion answers one never there.
func versionGone(w http.ResponseWriter, region string, img *Image, version string) {
	notFound(w, fmt.Sprintf("MicroVMImage not found for MicroVMImage: %s, Version: %s",
		imageARN(region, img.Name), version))
}

func (h *handlers) getVersion(w http.ResponseWriter, r *http.Request) {
	_, img, v, _, ok := h.lookupVersion(w, r)
	if !ok {
		return
	}
	api.WriteJSON(w, http.StatusOK, versionDetail(img, v))
}

func (h *handlers) listVersions(w http.ResponseWriter, r *http.Request) {
	live, _, ok := h.lookup(w, r)
	if !ok {
		return
	}
	img := h.svc.Snapshot(live)
	page, next, perr := paging.Slice(r.URL.Query(), paging.Standard, maxResultsLimit, "ListMicrovmImageVersions|"+img.Region+"|"+img.Name, img.Versions)
	if perr != nil {
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, v := range page {
		items = append(items, versionDetail(img, v))
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "nextToken": paging.Next(next)})
}

func (h *handlers) updateVersion(w http.ResponseWriter, r *http.Request) {
	live, snap, v, region, ok := h.lookupVersion(w, r)
	if !ok {
		return
	}
	// A PATCH while the image is mid-update is a 409, recorded, and it is a
	// ConflictException rather than the ValidationException the terminal-VM
	// case returns.
	conflict := func() {
		api.WriteError(w, http.StatusConflict, "ConflictException", map[string]any{
			"message": "MicroVM Image is already in state: " + StateUpdating,
		})
	}
	if snap.State == StateUpdating {
		conflict()
		return
	}
	var req struct {
		Status *string `json:"status"`
	}
	if err := decode(r, &req); err != nil {
		badRequest(w, "Invalid request body")
		return
	}
	if req.Status != nil {
		if *req.Status != StatusActive && *req.Status != StatusInactive {
			badRequest(w, fmt.Sprintf(
				"Value '%s' at 'status' failed to satisfy constraint: Member must satisfy enum value set: [ACTIVE, INACTIVE]",
				*req.Status))
			return
		}
	}
	img, updated, err := h.svc.SetVersionStatus(live, v.Version, req.Status)
	switch err {
	case nil:
	case ErrImageUpdating:
		conflict()
		return
	case ErrVersionNotFound:
		versionGone(w, region, snap, v.Version)
		return
	default:
		panic("images: unexpected version status error: " + err.Error())
	}
	api.WriteJSON(w, http.StatusOK, versionDetail(img, updated))
}

func (h *handlers) deleteVersion(w http.ResponseWriter, r *http.Request) {
	live, snap, v, region, ok := h.lookupVersion(w, r)
	if !ok {
		return
	}
	arn := imageARN(region, snap.Name)
	inUse := func() bool { return h.vms.HasRunningVMsOn(region, arn, v.Version) }
	switch state, err := h.svc.DeleteVersion(live, v.Version, inUse); err {
	case nil:
	case ErrImageInUse:
		// UNRECORDED: version-delete-running-vms — reuse-recorded
		// Deleting a version VMs still run was never recorded. It is refused
		// with the recorded image-delete message, for the same reason: the
		// VMs would outlive what they run.
		badRequest(w, "Cannot delete microvm image with running microvms.")
		return
	case ErrImageBuilding:
		badRequest(w, "Cannot delete MicroVM image in its current state: "+state)
		return
	case ErrVersionNotFound:
		versionGone(w, region, snap, v.Version)
		return
	default:
		panic("images: unexpected version delete error: " + err.Error())
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{
		"imageIdentifier": imageARN(region, snap.Name),
		"imageVersion":    v.Version,
		"state":           StateDeleting,
	})
}

func (h *handlers) listBuilds(w http.ResponseWriter, r *http.Request) {
	_, img, v, _, ok := h.lookupVersion(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	arch, perr := paging.Enum(q, "architecture", "ARM_64", "X86_64")
	if perr != nil {
		perr.Write(w)
		return
	}
	chipset, perr := paging.Enum(q, "chipset", "GRAVITON", "INTEL")
	if perr != nil {
		perr.Write(w)
		return
	}
	gen := q.Get("chipsetGeneration")
	var matched []*Build
	for _, b := range v.Builds {
		if (arch == "" || b.Architecture == arch) && (chipset == "" || b.Chipset == chipset) &&
			(gen == "" || b.ChipsetGeneration == gen) {
			matched = append(matched, b)
		}
	}
	scope := strings.Join([]string{"ListMicrovmImageBuilds", img.Region, img.Name, v.Version, arch, chipset, gen}, "|")
	page, next, perr := paging.Slice(q, paging.Standard, maxResultsLimit, scope, matched)
	if perr != nil {
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, b := range page {
		items = append(items, buildListItem(img, b))
	}
	api.WriteJSON(w, http.StatusOK, map[string]any{"items": items, "nextToken": paging.Next(next)})
}

func (h *handlers) getBuild(w http.ResponseWriter, r *http.Request) {
	_, img, v, _, ok := h.lookupVersion(w, r)
	if !ok {
		return
	}
	buildID := r.PathValue("buildId")
	for _, b := range v.Builds {
		if b.BuildID == buildID {
			api.WriteJSON(w, http.StatusOK, buildDetail(img, b))
			return
		}
	}
	notFound(w, "MicroVM image build not found: "+buildID)
}
