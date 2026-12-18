package images

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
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
	var req imageRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, "Invalid request body")
		return
	}

	// Required-member failures are reported together and in the recorded
	// order: baseImageArn, codeArtifact, buildRoleArn. A client fixing them
	// one round-trip at a time is a worse experience than the real service.
	if failures := req.constraints(true); len(failures) > 0 {
		validationError(w, failures)
		return
	}
	if req.Name == nil {
		validationError(w, []string{"Value null at 'name' failed to satisfy constraint: Member must not be null"})
		return
	}

	// UNRECORDED: image-client-token — follow-the-model
	// clientToken is the model's idempotency token: a retry carrying one this
	// region has seen answers with the image the first call made, as it
	// stands now, and makes nothing. The other members of the retry are not
	// compared with the first; what the service answers when they differ was
	// never seen. Asked before any quota, as a retry takes no more of one.
	if token := req.clientToken(); token != "" {
		if img, ok := h.svc.ByClientToken(region, token); ok {
			api.WriteJSON(w, http.StatusCreated, createDetail(img))
			return
		}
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

	spec, ok := h.spec(w, region, &req)
	if !ok {
		return
	}
	if req.Tags != nil {
		spec.Tags = make(map[string]string, len(req.Tags))
		for k, v := range req.Tags {
			spec.Tags[k] = v
		}
	}
	spec.ClientToken = req.clientToken()

	img, err := h.svc.Create(region, *req.Name, spec)
	switch err {
	case nil:
	case ErrSnapshotQuota:
		limits.WriteSnapshotThrottle(w, 5)
		return
	case ErrImageExists:
		badRequest(w, "MicroVM image already exists: "+*req.Name)
		return
	case ErrImagesQuota, ErrBuildsQuota:
		writeCountQuota(w, err)
		return
	default:
		panic("images: unexpected create error: " + err.Error())
	}
	api.WriteJSON(w, http.StatusCreated, createDetail(img))
}

// spec checks what the constraint layer does not — the memory tier, the base
// image and its version, the egress connectors — and returns the Spec a
// create or update builds from.
func (h *handlers) spec(w http.ResponseWriter, region string, req *imageRequest) (Spec, bool) {
	memory := DefaultMemoryMiB
	if len(req.Resources) > 0 && req.Resources[0].MinimumMemoryInMiB != nil {
		memory = *req.Resources[0].MinimumMemoryInMiB
		if !validTier(memory) {
			badRequest(w, fmt.Sprintf(
				"Value '%d' at 'resources.minimumMemoryInMiB' failed to satisfy constraint: Member must be one of %v",
				memory, MemoryTiers))
			return Spec{}, false
		}
	}

	if !managedimages.Has(region, *req.BaseImageArn) {
		badRequest(w, "Invalid base image ARN: "+*req.BaseImageArn)
		return Spec{}, false
	}
	requested := ""
	if req.BaseImageVersion != nil {
		requested = *req.BaseImageVersion
	}
	// UNRECORDED: base-image-version — reuse-recorded
	// A version the catalog does not have is refused in the recorded form
	// of a base image ARN it does not have. The recording echoed "1.0" for
	// catalog version "1", so "N" and "N.0" both name version N. An omitted
	// version builds on the newest AVAILABLE one, as the developer guide
	// says, and answers that version in the recorded "N.0" form, so Get's
	// answer is accepted when sent back on an update.
	base, ok := managedimages.ResolveVersion(region, *req.BaseImageArn, requested)
	if !ok {
		badRequest(w, "Invalid base image version: "+requested)
		return Spec{}, false
	}
	settings := req.settings()
	if settings.BaseImageVersion == nil {
		v := base + ".0"
		settings.BaseImageVersion = &v
	}
	arch, ok := oneArchitecture(w, req.architectures())
	if !ok {
		return Spec{}, false
	}
	// UNRECORDED: base-image-architecture — follow-the-guide
	// The guide gives the refusal as a ValidationException reading "The
	// requested CPU architecture ... is not available for base MicroVM
	// image". m80 fills the elision with the architecture, the base image
	// and its version.
	if !managedimages.Supports(region, *req.BaseImageArn, base, arch) {
		badRequest(w, fmt.Sprintf("The requested CPU architecture %s is not available for base MicroVM image %s version %s",
			arch, *req.BaseImageArn, base))
		return Spec{}, false
	}
	// UNRECORDED: image-egress-arn — reuse-recorded
	// The model types an image's egress connector as any string. Only ARNs
	// are accepted, as the service documents the member, and anything else
	// is refused in the recorded form of a base image ARN it does not know.
	// Whether the connector exists is not checked here.
	for _, nc := range req.EgressNetworkConnectors {
		if !strings.HasPrefix(nc, "arn:") || !strings.Contains(nc, ":network-connector:") {
			badRequest(w, "Invalid network connector ARN: "+nc)
			return Spec{}, false
		}
	}

	codeURI := ""
	if req.CodeArtifact.URI != nil {
		codeURI = *req.CodeArtifact.URI
	}
	return Spec{
		BaseImageArn:     *req.BaseImageArn,
		BaseVersion:      base,
		Architecture:     arch,
		BuildRoleArn:     *req.BuildRoleArn,
		CodeURI:          codeURI,
		Description:      req.Description,
		MemoryMiB:        memory,
		CPUArchitectures: req.architectures(),
		Settings:         settings,
	}, true
}

// oneArchitecture is the architecture a version builds for. The guide says
// each MicroVM image version has a fixed architecture, and ARM64 without
// cpuConfigurations.
//
// UNRECORDED: one-architecture-per-version — follow-the-guide
// A request naming two architectures is refused with a ValidationException
// in m80's own words; the service's were never recorded. Naming one
// architecture twice is one architecture.
func oneArchitecture(w http.ResponseWriter, requested []string) (string, bool) {
	arch := DefaultArchitecture
	for i, a := range requested {
		if i == 0 {
			arch = a
		} else if a != arch {
			badRequest(w, "A MicroVM image version has one CPU architecture; cpuConfigurations names "+
				strings.Join(requested, ", "))
			return "", false
		}
	}
	return arch, true
}

// writeCountQuota answers a count quota with the model's 402
// ServiceQuotaExceededException, under count-quota-message.
func writeCountQuota(w http.ResponseWriter, err error) {
	switch err {
	case ErrImagesQuota:
		limits.WriteQuotaExceeded(w, limits.ImagesQuotaMessage)
	case ErrVersionsQuota:
		limits.WriteQuotaExceeded(w, limits.VersionsQuotaMessage)
	default:
		limits.WriteQuotaExceeded(w, limits.BuildsQuotaMessage)
	}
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
	page, next, perr := paging.Slice(q, paging.Standard, maxResultsLimit, "ListMicrovmImages|"+region+"|"+filter, matched,
		// Images by name (list-sort-order).
		func(img *Image) string { return img.Name })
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
	var req imageRequest
	if err := decode(r, &req); err != nil {
		badRequest(w, "Invalid request body")
		return
	}

	// PUT is a full replace, recorded: omitting a required member is a
	// per-member validation error, not a merge with what is stored. name
	// and tags are not members of the update.
	req.Name, req.Tags = nil, nil
	if failures := req.constraints(false); len(failures) > 0 {
		validationError(w, failures)
		return
	}
	spec, ok := h.spec(w, region, &req)
	if !ok {
		return
	}
	spec.ClientToken = req.clientToken()

	snap, err := h.svc.Update(img, spec)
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
	case ErrVersionsQuota, ErrBuildsQuota:
		writeCountQuota(w, err)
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
	page, next, perr := paging.Slice(r.URL.Query(), paging.Standard, maxResultsLimit, "ListMicrovmImageVersions|"+img.Region+"|"+img.Name, img.Versions,
		// Versions by version number, ascending (list-sort-order).
		func(v *Version) string { return paging.NumString(v.Version) })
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
	page, next, perr := paging.Slice(q, paging.Standard, maxResultsLimit, scope, matched,
		// Builds by creation time, then chipset generation newest first (the
		// recorded order of a version's builds), then build id
		// (list-sort-order).
		func(b *Build) string {
			gen, _ := strconv.ParseInt(b.ChipsetGeneration, 10, 64)
			return paging.Num(b.CreatedAt.UnixNano()) + paging.Desc(gen) + b.BuildID
		})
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
