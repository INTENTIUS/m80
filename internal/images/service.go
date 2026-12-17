package images

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
)

// Service owns image state and the transitions between states.
//
// Every transition is scheduled on the clock rather than applied inline, so
// a build is observably PENDING then IN_PROGRESS then SUCCESSFUL the way the
// real one is. A test clock makes that instant; the running binary uses a
// short wall-clock delay so a demo looks like the service instead of like a
// mock.
type Service struct {
	clock clock.Clock
	store *store.Store

	// BuildDelay is one hop of the build state machine. Three hops separate
	// a create from a runnable image.
	BuildDelay time.Duration

	// SnapshotQuota, when set, caps concurrent image builds. A build is a
	// snapshot create, and ConcurrentSnapshotCreateLimitExceeded is the one
	// ThrottleReason KubeMicroVM's QuotaGuard testing cares about. Optional,
	// so the package still works standalone in its own tests.
	SnapshotQuota interface {
		AllowSnapshotCreate(inFlight int) bool
	}

	// Quotas, when set, holds the count quotas. Each is off unless a tester
	// sets it, and is checked under mu with the create it guards.
	Quotas interface {
		AllowImage(current int) bool
		AllowImageVersion(current int) bool
		AllowBuild(inFlight int) bool
	}

	// mu guards every mutable field of every Image, Version and Build this
	// service owns, as well as failNext. Build timers fire on their own
	// goroutines on the real clock, so a field written in a timer and read in
	// a handler is only safe if both sides hold mu. Handlers never read live
	// images: they render a Snapshot, a deep copy taken under mu, and every
	// change goes through a Service method that takes mu itself.
	mu sync.Mutex
	// failNext forces the next build to FAILED, the compensation-testing
	// lever. Keyed by image name so one failing image does not poison a
	// suite running several.
	failNext map[string]bool
}

func NewService(c clock.Clock, s *store.Store, buildDelay time.Duration) *Service {
	return &Service{clock: c, store: s, BuildDelay: buildDelay, failNext: map[string]bool{}}
}

func (s *Service) collection(region string) *store.Collection[*Image] {
	return store.CollectionOf[*Image](s.store.Region(region), "images")
}

// FailNextBuild arms the failure-injection lever for an image name.
func (s *Service) FailNextBuild(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext[name] = true
}

func (s *Service) takeFailFlagLocked(name string) bool {
	if s.failNext[name] {
		delete(s.failNext, name)
		return true
	}
	return false
}

// Get returns an image by name or ARN. The pointer is live service state:
// read it through Snapshot, change it through the Service's methods.
func (s *Service) Get(region, identifier string) (*Image, bool) {
	return s.collection(region).Get(nameOf(region, identifier))
}

// Snapshot deep-copies an image, its versions and their builds under the
// lock, so a handler renders one consistent view rather than fields a build
// timer is midway through changing.
func (s *Service) Snapshot(img *Image) *Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	return img.clone()
}

// Snapshots is List with every image copied under one acquisition of the
// lock, so a list response cannot show two images from different instants.
func (s *Service) Snapshots(region string) []*Image {
	imgs := s.List(region)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*Image, 0, len(imgs))
	for _, img := range imgs {
		out = append(out, img.clone())
	}
	return out
}

func (img *Image) clone() *Image {
	c := *img
	c.Tags = copyTags(img.Tags)
	c.CPUArchitectures = cloneStrings(img.CPUArchitectures)
	c.Settings = img.Settings.clone()
	c.updateTokens = nil
	c.LatestActive = cloneStr(img.LatestActive)
	c.LatestFailed = cloneStr(img.LatestFailed)
	c.Versions = make([]*Version, 0, len(img.Versions))
	for _, v := range img.Versions {
		vc := *v
		vc.CPUArchitectures = cloneStrings(v.CPUArchitectures)
		vc.Settings = v.Settings.clone()
		vc.Tags = copyTags(v.Tags)
		vc.Builds = make([]*Build, 0, len(v.Builds))
		for _, b := range v.Builds {
			bc := *b
			bc.StateReason = cloneStr(b.StateReason)
			vc.Builds = append(vc.Builds, &bc)
		}
		c.Versions = append(c.Versions, &vc)
	}
	return &c
}

func cloneStr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneStrings keeps nil distinct from empty: an image created without
// cpuConfigurations answers null, one created with an empty list answers [].
func cloneStrings(in []string) []string {
	if in == nil {
		return nil
	}
	return append([]string{}, in...)
}

// ResolveRunnable reports the newest version a VM could run: an image that
// exists but has no version that finished building cannot back a VM, so a
// run against a still-CREATING image is a miss rather than a VM that would
// never start.
func (s *Service) ResolveRunnable(region, identifier string) (string, string, bool) {
	img, ok := s.Get(region, identifier)
	if !ok {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if img.LatestActive == nil {
		return "", "", false
	}
	return imageARN(region, img.Name), *img.LatestActive, true
}

// ResolveRunnableVersion reports whether a VM could run one named version:
// the image ARN when the image has this version, its build finished, and it is
// not draining. Read under the lock, as the build timers write those fields.
func (s *Service) ResolveRunnableVersion(region, identifier, version string) (string, bool) {
	img, ok := s.Get(region, identifier)
	if !ok {
		return "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !img.runnableLocked(version) {
		return "", false
	}
	return imageARN(region, img.Name), true
}

// RunOn implements the vms package's ImageResolver. It resolves the image
// and version a VM would run — the newest built version when version is
// empty — and calls launch while still holding the images lock, so a delete
// cannot mark the image between the resolution and the VM being published
// (#70). An image already DELETING is not there to run.
//
// Lock order: the images lock is taken before the vms lock and never after
// it. launch takes the vms lock; Delete holds the images lock and asks vms,
// which takes the vms lock. Nothing in vms calls into images while holding
// its own lock.
func (s *Service) RunOn(region, identifier, version string, launch func(arn, version string, memoryMiB int, architecture string)) (imageFound, versionFound bool) {
	img, ok := s.Get(region, identifier)
	if !ok {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// UNRECORDED: run-deleting-image — reuse-recorded
	// A run against an image that is draining. Never recorded; it answers as
	// an image with nothing to run, the recorded RunMicrovm miss, since a VM
	// started now would outlive the image it runs on.
	if img.State == StateDeleting || img.LatestActive == nil {
		return false, false
	}
	if version == "" {
		version = *img.LatestActive
		// LatestActive is kept to a runnable version, so this holds; it is
		// checked anyway rather than trusted.
		if !img.runnableLocked(version) {
			return false, false
		}
	} else if !img.runnableLocked(version) {
		return true, false
	}
	memory := img.MemoryMiB
	if memory == 0 {
		memory = DefaultMemoryMiB
	}
	// Every MicroVM inherits the architecture of the version it runs.
	arch := DefaultArchitecture
	if v, ok := img.Version(version); ok && v.Architecture != "" {
		arch = v.Architecture
	}
	launch(imageARN(region, img.Name), version, memory, arch)
	return true, true
}

// runnableLocked reports whether a VM could run this version. The version's
// ACTIVE or INACTIVE status is not consulted: what INACTIVE does to a run was
// never recorded, and the newest-version path has never looked at it either.
func (img *Image) runnableLocked(version string) bool {
	v, ok := img.Version(version)
	return ok && v.State == BuildSuccessful && !v.Deleting
}

// recomputeLatestLocked points LatestActive and LatestFailed at the newest
// version, in mint order, that built or failed and is not draining. Called
// whenever a build settles or a version starts draining or goes, so a run
// can never resolve to a version that is on its way out.
func (img *Image) recomputeLatestLocked() {
	img.LatestActive, img.LatestFailed = nil, nil
	for _, v := range img.Versions {
		if v.Deleting {
			continue
		}
		name := v.Version
		switch v.State {
		case BuildSuccessful:
			img.LatestActive = &name
		case BuildFailed:
			img.LatestFailed = &name
		}
	}
}

// List returns images sorted by name, so responses are stable across calls.
func (s *Service) List(region string) []*Image {
	c := s.collection(region)
	keys := c.Keys()
	sortStrings(keys)
	out := make([]*Image, 0, len(keys))
	for _, k := range keys {
		if img, ok := c.Get(k); ok {
			out = append(out, img)
		}
	}
	return out
}

// Create refusals. The handler maps each to the service's recorded answer.
var (
	ErrImageExists     = errors.New("image already exists")
	ErrSnapshotQuota   = errors.New("concurrent snapshot creates exceeded")
	ErrImageBuilding   = errors.New("image is building")
	ErrImageUpdating   = errors.New("image is updating")
	ErrVersionNotFound = errors.New("version not found")
	ErrImageInUse      = errors.New("image has running microvms")
	ErrImageDeleting   = errors.New("image is deleting")
	ErrImagesQuota     = errors.New("images quota reached")
	ErrVersionsQuota   = errors.New("versions per image quota reached")
	ErrBuildsQuota     = errors.New("concurrent builds quota reached")
)

// Create mints an image and its first version, then starts the build. The
// name check, the snapshot-create cap and the publish happen under one
// acquisition of the lock: checked and then created in two steps, two
// concurrent creates could both pass a cap only one fits under, or both
// claim one name.
func (s *Service) Create(region, name string, spec Spec) (*Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if earlier, ok := s.byClientTokenLocked(region, spec.ClientToken); ok {
		return earlier.clone(), nil
	}
	if q := s.SnapshotQuota; q != nil && !q.AllowSnapshotCreate(s.buildsInFlightLocked(region)) {
		return nil, ErrSnapshotQuota
	}
	// The name stays reserved through the asynchronous delete window, so a
	// create during it is refused rather than resurrecting the image.
	if _, exists := s.Get(region, name); exists {
		return nil, ErrImageExists
	}
	if q := s.Quotas; q != nil {
		if !q.AllowImage(len(s.collection(region).Keys())) {
			return nil, ErrImagesQuota
		}
		if !q.AllowBuild(s.buildsInFlightLocked(region)) {
			return nil, ErrBuildsQuota
		}
	}

	now := s.clock.Now()
	img := &Image{
		ID:           newUUID(),
		Name:         name,
		Region:       region,
		State:        StateCreating,
		CreatedAt:    now,
		UpdatedAt:    now,
		Description:  spec.Description,
		BaseImageArn: spec.BaseImageArn,
		BuildRoleArn: spec.BuildRoleArn,
		CodeURI:      spec.CodeURI,
		MemoryMiB:    spec.MemoryMiB,
		Tags:         copyTags(spec.Tags),
		Settings:     spec.Settings.clone(),
		ClientToken:  spec.ClientToken,
	}
	img.CPUArchitectures = cloneStrings(spec.CPUArchitectures)
	v := s.mintVersionLocked(img, "1.0", spec)
	img.LatestVersion = v.Version
	s.collection(region).Put(name, img)
	s.startBuildLocked(img, v, StateCreated)
	return img.clone(), nil
}

// Update is a full replace that mints a new version, recorded: the PUT moves
// the image through UPDATING and a rebuild appears as 2.0. It returns the
// image as it stands after the update, for the response.
//
// A DELETING image is refused with ErrImageDeleting: updating it would turn
// it UPDATING while its removal is already scheduled. An update mints a
// build, so it counts against the snapshot-create cap exactly as a create
// does, checked under the same lock.
func (s *Service) Update(img *Image, spec Spec) (*Image, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if img.State == StateDeleting {
		return nil, ErrImageDeleting
	}
	// A retried update answers with the image as it stands and mints
	// nothing, under image-client-token.
	if _, seen := img.updateTokens[spec.ClientToken]; seen && spec.ClientToken != "" {
		return img.clone(), nil
	}
	// UNRECORDED: update-snapshot-cap — extrapolate
	// Whether an update's rebuild counts against the concurrent snapshot
	// cap was never observed. It is the same build a create starts, so it
	// counts, and is refused with the create path's throttle.
	if q := s.SnapshotQuota; q != nil && !q.AllowSnapshotCreate(s.buildsInFlightLocked(img.Region)) {
		return nil, ErrSnapshotQuota
	}
	if q := s.Quotas; q != nil {
		if !q.AllowImageVersion(img.ActiveVersions()) {
			return nil, ErrVersionsQuota
		}
		if !q.AllowBuild(s.buildsInFlightLocked(img.Region)) {
			return nil, ErrBuildsQuota
		}
	}
	now := s.clock.Now()
	img.stateSeq++
	img.State = StateUpdating
	img.UpdatedAt = now
	img.Description = spec.Description
	img.BaseImageArn = spec.BaseImageArn
	img.BuildRoleArn = spec.BuildRoleArn
	img.CodeURI = spec.CodeURI
	img.MemoryMiB = spec.MemoryMiB
	img.CPUArchitectures = cloneStrings(spec.CPUArchitectures)
	img.Settings = spec.Settings.clone()

	v := s.mintVersionLocked(img, nextVersion(img.LatestVersion), spec)
	img.LatestVersion = v.Version
	if spec.ClientToken != "" {
		if img.updateTokens == nil {
			img.updateTokens = map[string]string{}
		}
		img.updateTokens[spec.ClientToken] = v.Version
	}
	s.startBuildLocked(img, v, StateUpdated)
	return img.clone(), nil
}

// Spec is the mutable half of an image, shared by create and update.
type Spec struct {
	BaseImageArn string
	// BaseVersion is the catalog version the build uses.
	BaseVersion string
	// Architecture is the one the version builds for.
	Architecture string
	BuildRoleArn string
	CodeURI      string
	Description  *string
	MemoryMiB    int
	// CPUArchitectures is the request's cpuConfigurations, one validated
	// Architecture per entry. nil means the member was absent.
	CPUArchitectures []string
	Settings         Settings
	// Tags are the create's; an update carries none.
	Tags        map[string]string
	ClientToken string
}

// ByClientToken finds the image an earlier create with this clientToken
// made, as it stands now.
func (s *Service) ByClientToken(region, token string) (*Image, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	img, ok := s.byClientTokenLocked(region, token)
	if !ok {
		return nil, false
	}
	return img.clone(), true
}

func (s *Service) byClientTokenLocked(region, token string) (*Image, bool) {
	if token == "" {
		return nil, false
	}
	for _, img := range s.List(region) {
		if img.ClientToken == token {
			return img, true
		}
	}
	return nil, false
}

func (s *Service) mintVersionLocked(img *Image, version string, spec Spec) *Version {
	now := s.clock.Now()
	v := &Version{
		Version:      version,
		State:        BuildPending,
		Status:       StatusActive,
		BaseImageArn: spec.BaseImageArn,
		BaseVersion:  spec.BaseVersion,
		BuildRoleArn: spec.BuildRoleArn,
		CodeURI:      spec.CodeURI,
		Description:  spec.Description,
		MemoryMiB:    spec.MemoryMiB,
		CreatedAt:    now,
		UpdatedAt:    now,

		CPUArchitectures: cloneStrings(spec.CPUArchitectures),
		Settings:         spec.Settings.clone(),
		Tags:             copyTags(spec.Tags),
	}
	// Two builds per version, one per chipset generation, newest first —
	// recorded for ARM_64 on Graviton.
	//
	// UNRECORDED: x86-build-chipset — reuse-recorded
	// An X86_64 build has never been recorded. Its chipset is INTEL, the
	// model's x86 member of Chipset. No INTEL generation is known, so it
	// reuses the recorded pair, 4 then 3, rather than coin one.
	arch := spec.Architecture
	if arch == "" {
		arch = DefaultArchitecture
	}
	v.Architecture = arch
	for _, gen := range []string{"4", "3"} {
		v.Builds = append(v.Builds, &Build{
			BuildID:           newUUID(),
			ImageVersion:      version,
			State:             BuildPending,
			Architecture:      arch,
			Chipset:           chipsetFor(arch),
			ChipsetGeneration: gen,
			CreatedAt:         now,
		})
	}
	img.Versions = append(img.Versions, v)
	return v
}

// chipsetFor maps an architecture to the model's Chipset.
func chipsetFor(arch string) string {
	if arch == "X86_64" {
		return "INTEL"
	}
	return "GRAVITON"
}

// UNRECORDED: build-pending-visible — follow-the-model
// startBuildLocked walks PENDING → IN_PROGRESS → SUCCESSFUL, then settles the
// image into settledState. Each hop is a separate timer so every state is
// observable to a poller rather than collapsing into one jump.
//
// The caller holds s.mu. Each timer callback runs later on its own goroutine
// under the real clock, so each takes s.mu for itself.
func (s *Service) startBuildLocked(img *Image, v *Version, settledState string) {
	fail := s.takeFailFlagLocked(img.Name)
	seq := img.stateSeq

	s.clock.After(s.BuildDelay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		v.State = BuildInProgress
		v.UpdatedAt = s.clock.Now()
		for _, b := range v.Builds {
			b.State = BuildInProgress
		}

		s.clock.After(s.BuildDelay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			now := s.clock.Now()
			v.UpdatedAt = now
			if fail {
				v.State = BuildFailed
				for _, b := range v.Builds {
					b.State = BuildFailed
					reason := "build failed by m80 failure injection"
					b.StateReason = &reason
				}
			} else {
				v.State = BuildSuccessful
				for _, b := range v.Builds {
					b.State = BuildSuccessful
				}
			}
			img.recomputeLatestLocked()

			// The image settles one hop after its version does, which is why
			// a poll on the image sees CREATED only after the build lands.
			// Only if nothing has changed the image's state since this build
			// was armed: a delete or a newer update in between owns it now.
			s.clock.After(s.BuildDelay, func() {
				s.mu.Lock()
				defer s.mu.Unlock()
				if img.stateSeq != seq {
					return
				}
				img.State = settledState
				img.UpdatedAt = s.clock.Now()
			})
		})
	})
}

// Version returns a version of an image by its version string.
func (img *Image) Version(version string) (*Version, bool) {
	for _, v := range img.Versions {
		if v.Version == version {
			return v, true
		}
	}
	return nil, false
}

// ActiveVersions counts versions that are not draining, which is what makes
// an image deletable or not.
func (img *Image) ActiveVersions() int {
	n := 0
	for _, v := range img.Versions {
		if !v.Deleting {
			n++
		}
	}
	return n
}

// Building reports whether any version is still working, which the service
// refuses to delete over.
func (img *Image) Building() bool {
	for _, v := range img.Versions {
		if v.State == BuildPending || v.State == BuildInProgress {
			return true
		}
	}
	return false
}

// SetVersionStatus applies a version status PATCH. A PATCH while the image
// is mid-update is refused, recorded as a 409; the handler checks that on a
// snapshot first so its answer keeps the recorded precedence over body
// validation, and this checks it again under the lock so an update that
// lands in between cannot slip past. A nil status changes nothing and
// returns the current view.
func (s *Service) SetVersionStatus(img *Image, version string, status *string) (*Image, *Version, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if img.State == StateUpdating {
		return nil, nil, ErrImageUpdating
	}
	v, ok := img.Version(version)
	if !ok {
		return nil, nil, ErrVersionNotFound
	}
	if status != nil {
		v.Status = *status
		v.UpdatedAt = s.clock.Now()
	}
	snap := img.clone()
	sv, _ := snap.Version(version)
	return snap, sv, nil
}

// DeleteVersion starts a version draining. Recorded as asynchronous: the
// response says DELETING and the version lingers. A version still building
// is refused with ErrImageBuilding and its state, so the check and the
// mark happen under one acquisition of the lock.
//
// inUse reports whether a VM still runs this version, asked under the images
// lock for the same reason as Delete's; a version in use is refused with
// ErrImageInUse. Marking a version draining moves LatestActive off it, so no
// run resolves to it from then on.
func (s *Service) DeleteVersion(img *Image, version string, inUse func() bool) (state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := img.Version(version)
	if !ok {
		return "", ErrVersionNotFound
	}
	if inUse != nil && inUse() {
		return v.State, ErrImageInUse
	}
	if v.State == BuildPending || v.State == BuildInProgress {
		return v.State, ErrImageBuilding
	}
	v.Deleting = true
	v.UpdatedAt = s.clock.Now()
	img.recomputeLatestLocked()
	s.clock.After(s.BuildDelay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		remaining := img.Versions[:0]
		for _, existing := range img.Versions {
			if existing != v {
				remaining = append(remaining, existing)
			}
		}
		img.Versions = remaining
		img.recomputeLatestLocked()
	})
	return v.State, nil
}

// Delete starts an image draining. The name stays reserved for the window,
// recorded: a create reusing it during the window is refused as already
// existing. An image with a version still building is refused with
// ErrImageBuilding and the image's state, checked under the same lock as
// the mark.
//
// inUse reports whether a VM still runs off the image, and is asked under the
// images lock, so no run can publish a VM between the check and the mark:
// RunOn holds the same lock across its launch (#70). It takes the vms lock,
// which is the lock order RunOn states.
func (s *Service) Delete(img *Image, inUse func() bool) (state string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if inUse != nil && inUse() {
		return img.State, ErrImageInUse
	}
	if img.Building() {
		return img.State, ErrImageBuilding
	}
	img.stateSeq++
	img.State = StateDeleting
	img.UpdatedAt = s.clock.Now()
	s.clock.After(s.BuildDelay, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.collection(img.Region).Delete(img.Name)
	})
	return img.State, nil
}

// nameOf accepts either a bare name or a full ARN, since the service takes
// ARNs in image paths and humans type names.
func nameOf(region, identifier string) string {
	prefix := imageARN(region, "")
	if len(identifier) > len(prefix) && identifier[:len(prefix)] == prefix {
		return identifier[len(prefix):]
	}
	return identifier
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Tags and SetTags implement the tags package's Resource over image ARNs.
// The tag set lives on the image so it appears in the image's own responses;
// a copy kept in the tags package would be a second truth.
func (s *Service) Tags(region, arn string) (map[string]string, bool) {
	img, ok := s.Get(region, arn)
	if !ok || !strings.Contains(arn, ":microvm-image:") {
		return nil, false
	}
	// Under the lock, and copied. SetTags writes this field under the same
	// mutex and this read took none, so a concurrent TagResource and ListTags
	// against one image raced on the map reference — a real race in the
	// shipped binary, invisible to the suite because nothing exercised tag
	// reads and writes at the same time.
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyTags(img.Tags), true
}

// copyTags hands out a copy rather than the service's own map. Returning the
// live one makes a read accessor a write path: a caller that writes a key
// writes service state with no lock held. Every caller today copies before
// mutating, so nothing was broken — the contract was.
func copyTags(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func (s *Service) SetTags(region, arn string, tags map[string]string) bool {
	return s.UpdateTags(region, arn, func(map[string]string) map[string]string { return tags })
}

// UpdateTags reads, changes and writes an image's tags under one acquisition
// of the lock, so two concurrent TagResource calls cannot each write back a
// map missing the other's keys. An image removed between the lookup and the
// lock reports false, as a miss.
func (s *Service) UpdateTags(region, arn string, update func(map[string]string) map[string]string) bool {
	img, ok := s.Get(region, arn)
	if !ok || !strings.Contains(arn, ":microvm-image:") {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, still := s.Get(region, arn); !still || current != img {
		return false
	}
	img.Tags = update(copyTags(img.Tags))
	return true
}

// MemoryMiB reports what a VM launched off this image allocates, for the
// account memory ceiling (#15). A miss reports the default tier rather than
// zero: a VM that cannot resolve its image never gets as far as the quota
// check, and zero would silently make the ceiling unreachable.
func (s *Service) MemoryMiB(region, identifier string) int {
	img, ok := s.Get(region, identifier)
	if !ok {
		return DefaultMemoryMiB
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if img.MemoryMiB == 0 {
		return DefaultMemoryMiB
	}
	return img.MemoryMiB
}

// BuildsInFlight counts versions still building, for the concurrent
// snapshot-create cap.
func (s *Service) BuildsInFlight(region string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buildsInFlightLocked(region)
}

func (s *Service) buildsInFlightLocked(region string) int {
	n := 0
	for _, img := range s.List(region) {
		for _, v := range img.Versions {
			if v.State == BuildPending || v.State == BuildInProgress {
				n++
			}
		}
	}
	return n
}
