// Package vms implements the MicroVM resource: run, get, list, suspend,
// resume, terminate, and the three timers that bound a VM's life.
//
// Two recorded facts shape everything here. VM ids are microvm-<uuid>, not
// the mv-… the docs guessed, and every VM carries managed default connectors
// on both directions — INTERNET_EGRESS out and HTTP_INGRESS in — neither of
// which appears in the model's NetworkConnectorType enum.
//
// Every mutable field of every VM is guarded by the service mutex. The
// transitions run on clock callbacks, which under clock.Real are separate
// goroutines, while handlers read the same fields to build a response. Tests
// use clock.Test, whose callbacks run on the test goroutine, so -race cannot
// see that collision; it is real in the shipped binary regardless.
package vms

import (
	"errors"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
)

// VM states, from MicrovmState. There is no RESUMING: recorded, a resume goes
// SUSPENDED straight to RUNNING with nothing sampled between.
const (
	StatePending     = "PENDING"
	StateRunning     = "RUNNING"
	StateSuspending  = "SUSPENDING"
	StateSuspended   = "SUSPENDED"
	StateTerminating = "TERMINATING"
	StateTerminated  = "TERMINATED"
)

// MaximumDurationSeconds is the eight-hour session cap a VM reports when its
// run named none, and the most maximumDurationInSeconds may ask for. The
// service enforces the cap whatever state the VM is in.
const MaximumDurationSeconds = 28800

// MaximumDuration is MaximumDurationSeconds as a duration.
const MaximumDuration = MaximumDurationSeconds * time.Second

// IdlePolicy is echoed back as given. The policy is optional, and when it is
// present the model marks all three members required, so a VM's policy always
// carries both durations; the handler refuses one that does not.
//
// The policy is written once, at Run, and read thereafter; nothing mutates it
// in place, which is why a VM snapshot can share the pointer.
type IdlePolicy struct {
	AutoResumeEnabled        bool `json:"autoResumeEnabled"`
	MaxIdleDurationSeconds   *int `json:"maxIdleDurationSeconds,omitempty"`
	SuspendedDurationSeconds *int `json:"suspendedDurationSeconds,omitempty"`
}

type VM struct {
	ID           string
	Region       string
	ImageArn     string
	ImageVersion string
	State        string
	StartedAt    time.Time
	TerminatedAt *time.Time
	StateReason  *string
	IdlePolicy   *IdlePolicy
	Endpoint     string

	// LastActivity is when the endpoint last saw traffic. The idle timer
	// measures from here, not from when it happened to be armed.
	LastActivity time.Time

	// Marker is the state marker: a monotonic counter bumped by every
	// endpoint request and never reset, so a client that reads it through the
	// endpoint stub (#12) across a suspend and resume can prove the VM's
	// state survived rather than being rebuilt.
	Marker uint64

	// MemoryMiB is what this VM allocates, copied from its image at launch
	// so the account ceiling can be totalled without asking images again.
	MemoryMiB int
	// Architecture is its image version's, for the per-architecture pools.
	Architecture string

	// Fixed at Run from the request and never changed after, so reading them
	// off a snapshot is safe. ExecutionRoleArn, KmsKeyIdentifier, the
	// connector lists and MaximumDurationSeconds reach the wire; the rest are
	// kept because the request carried them and nothing on the wire shows
	// them.
	MaximumDurationSeconds int
	ExecutionRoleArn       *string
	KmsKeyIdentifier       *string
	RunHookPayload         *string
	Logging                []byte
	Ingress, Egress        []string
	// ConnectorIDs are the caller's own connectors the VM uses, resolved to
	// ids, so connectors can ask whether one is still in use.
	ConnectorIDs []string
	ClientToken  string

	// Tags is set through the tags API. No recorded VM response carries a
	// tags member, so it never reaches the wire.
	Tags map[string]string

	// leftRunning is closed when the VM leaves its current RUNNING period,
	// so the endpoint can end a proxied connection, a WebSocket included,
	// that the VM can no longer serve. Made on demand by Admit; nil when no
	// one is waiting.
	leftRunning chan struct{}

	// stateSeq is bumped on every state change. A timer captures it when
	// armed and does nothing if it no longer matches, which is how a stale
	// idle or suspend-cap timer from an earlier RUNNING or SUSPENDED period
	// stays harmless — clock.Clock has no cancel, by design.
	stateSeq uint64
}

// Terminal reports whether the VM can still change state. Mutating a
// terminated VM is a 400 ValidationException, recorded — not either of the
// conflict types the model offers.
//
// Callers outside this package read it off a Snapshot; inside, it is only
// safe under the service mutex.
func (v *VM) Terminal() bool {
	return v.State == StateTerminated
}

type Service struct {
	clock clock.Clock
	store *store.Store

	// Connectors, when set, is asked whether a connector a run names exists.
	// Set once at startup, before any request.
	Connectors ConnectorResolver

	// tokens maps a region and clientToken to the VM that token made, under
	// mu, so a retried RunMicrovm answers with the same VM.
	tokens map[string]*VM

	// Transition is one hop of a VM state machine: PENDING to RUNNING,
	// SUSPENDING to SUSPENDED, TERMINATING to TERMINATED.
	Transition time.Duration

	// mu guards every mutable field of every VM this service owns. One lock
	// rather than one per VM: an emulator has no contention worth splitting,
	// and a single lock is one fewer ordering rule to get wrong.
	mu sync.Mutex
}

func NewService(c clock.Clock, s *store.Store, transition time.Duration) *Service {
	return &Service{clock: c, store: s, Transition: transition, tokens: map[string]*VM{}}
}

func (s *Service) collection(region string) *store.Collection[*VM] {
	return store.CollectionOf[*VM](s.store.Region(region), "microvms")
}

func (s *Service) Get(region, id string) (*VM, bool) {
	return s.collection(region).Get(id)
}

// Snapshot copies a VM's mutable state under the lock, so a handler renders
// one consistent view rather than reading fields a transition is midway
// through changing.
func (s *Service) Snapshot(vm *VM) VM {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *vm
}

// List returns VMs sorted by id so responses are stable. Terminated VMs stay
// listed — recorded, and the reason a recorded ListMicrovms fixture can never
// match a fresh emulator.
func (s *Service) List(region string) []*VM {
	c := s.collection(region)
	keys := c.Keys()
	sortStrings(keys)
	out := make([]*VM, 0, len(keys))
	for _, k := range keys {
		if vm, ok := c.Get(k); ok {
			out = append(out, vm)
		}
	}
	return out
}

// Snapshots is List with every VM copied under one acquisition of the lock,
// so a list response cannot show two VMs from different instants.
func (s *Service) Snapshots(region string) []VM {
	vms := s.List(region)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]VM, 0, len(vms))
	for _, vm := range vms {
		out = append(out, *vm)
	}
	return out
}

// Spec is what a RunMicrovm request fixes about a VM for its whole life.
type Spec struct {
	ImageArn     string
	ImageVersion string
	MemoryMiB    int
	Architecture string
	IdlePolicy   *IdlePolicy
	// MaximumDurationSeconds is the session cap; zero means the eight-hour
	// default.
	MaximumDurationSeconds int
	ExecutionRoleArn       *string
	KmsKeyIdentifier       *string
	RunHookPayload         *string
	Logging                []byte
	Ingress, Egress        []string
	ConnectorIDs           []string
	ClientToken            string
}

func tokenKey(region, token string) string { return region + "\x00" + token }

// ByClientToken finds the VM an earlier run with this clientToken made.
func (s *Service) ByClientToken(region, token string) (*VM, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm, ok := s.tokens[tokenKey(region, token)]
	return vm, ok
}

// Run is RunWithin with no account ceiling.
func (s *Service) Run(region string, spec Spec) *VM {
	vm, _ := s.RunWithin(region, spec, nil)
	return vm
}

// QuotaError is RunWithin's refusal: the run would take the account past its
// ceiling, or its architecture past that pool, named in Architecture. It
// carries the numbers for the diagnostic log.
type QuotaError struct {
	AllocatedMiB, WantMiB int
	Architecture          string
}

func (e *QuotaError) Error() string { return "account quota exceeded" }

// RunWithin creates a VM in PENDING and schedules it into RUNNING, if the
// account ceiling has room for it. The session cap is armed here and never
// re-armed: it bounds total life from launch, regardless of how the VM spends
// it.
//
// The clientToken lookup, the quota check and the publish happen under one
// acquisition of mu (#70). Checked and then created in two steps, two
// concurrent runs could both pass a ceiling only one fits under, or two
// retries with one token both launch.
//
// Lock order: the images lock, when held, is taken before mu and never after
// it. The RunMicrovm handler calls this from inside images.Service.RunOn,
// which holds the images lock so the image cannot start deleting until the VM
// is published; an image delete holds the images lock and then asks
// HasRunningVMs, which takes mu. Nothing here calls into images while holding
// mu. The quota's own lock and the store's are leaves, taken under mu.
func (s *Service) RunWithin(region string, spec Spec, quota Quota) (*VM, error) {
	id := "microvm-" + newUUID()
	now := s.clock.Now()
	if spec.Architecture == "" {
		spec.Architecture = "ARM_64"
	}
	duration := spec.MaximumDurationSeconds
	if duration == 0 {
		duration = MaximumDurationSeconds
	}
	vm := &VM{
		ID:                     id,
		Region:                 region,
		ImageArn:               spec.ImageArn,
		ImageVersion:           spec.ImageVersion,
		State:                  StatePending,
		MemoryMiB:              spec.MemoryMiB,
		Architecture:           spec.Architecture,
		StartedAt:              now,
		LastActivity:           now,
		IdlePolicy:             spec.IdlePolicy,
		MaximumDurationSeconds: duration,
		ExecutionRoleArn:       spec.ExecutionRoleArn,
		KmsKeyIdentifier:       spec.KmsKeyIdentifier,
		RunHookPayload:         spec.RunHookPayload,
		Logging:                spec.Logging,
		Ingress:                spec.Ingress,
		Egress:                 spec.Egress,
		ConnectorIDs:           spec.ConnectorIDs,
		ClientToken:            spec.ClientToken,
		// The endpoint hostname is a bare UUID, not the microvm- prefixed id.
		Endpoint: newUUID() + ".lambda-microvm." + region + ".on.aws",
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if spec.ClientToken != "" {
		if earlier, ok := s.tokens[tokenKey(region, spec.ClientToken)]; ok {
			return earlier, nil
		}
	}
	if quota != nil {
		allocated, live := s.allocatedLocked(region)
		if !quota.AllowMemory(allocated, spec.MemoryMiB) || !quota.AllowMicrovm(live) {
			return nil, &QuotaError{AllocatedMiB: allocated, WantMiB: spec.MemoryMiB}
		}
		if inPool := s.allocatedToLocked(region, spec.Architecture); !quota.AllowArchitectureMemory(spec.Architecture, inPool, spec.MemoryMiB) {
			return nil, &QuotaError{AllocatedMiB: inPool, WantMiB: spec.MemoryMiB, Architecture: spec.Architecture}
		}
	}
	if spec.ClientToken != "" {
		s.tokens[tokenKey(region, spec.ClientToken)] = vm
	}
	// Published under the lock, so the next run's quota count sees it.
	s.collection(region).Put(id, vm)
	seq := vm.stateSeq
	s.clock.After(s.Transition, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if vm.stateSeq != seq || vm.State != StatePending {
			return
		}
		s.enterRunningLocked(vm)
	})
	s.armSessionCap(vm)
	return vm, nil
}

// Suspend walks a VM to SUSPENDED through SUSPENDING.
//
// UNRECORDED: suspend-non-running — safest-of-two
//
// Suspending an already suspending or suspended VM is a no-op answered 200,
// and so is suspending one on its way to TERMINATED. Neither was recorded, and
// between inventing an error type and being idempotent, idempotent is the
// safer guess for a consumer whose reconcile loop may re-issue the call.
// PENDING is allowed through for the same reason.
//
// A terminated VM is refused with ErrTerminated, checked under the same lock
// as the change, so a terminate landing between a check and the call cannot
// be undone.
func (s *Service) Suspend(vm *VM) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm.Terminal() {
		return ErrTerminated
	}
	switch vm.State {
	case StatePending, StateRunning:
		s.beginSuspendLocked(vm)
	}
	return nil
}

// Resume returns a suspended VM to RUNNING with no state in between.
//
// Recorded 2026-07-30: a five-second poll across a full cycle saw SUSPENDED
// then RUNNING and nothing else, while the same poll did catch PENDING on the
// initial launch — so the two paths genuinely differ and this is not a
// sampling artifact. The enum has no RESUMING to occupy anyway.
//
// A VM still in SUSPENDING resumes too: its pending transition finds a
// changed stateSeq and does nothing.
//
// A terminated VM is refused with ErrTerminated, as Suspend refuses it.
func (s *Service) Resume(vm *VM) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if vm.Terminal() {
		return ErrTerminated
	}
	switch vm.State {
	case StateSuspending, StateSuspended:
		s.enterRunningLocked(vm)
	}
	return nil
}

// ErrTerminated is Suspend's and Resume's refusal of a terminated VM.
var ErrTerminated = errors.New("microvm is terminated")

// Admit decides whether endpoint traffic reaches a VM, and records it, under
// one acquisition of the lock. A RUNNING VM is admitted; a SUSPENDED one is
// woken first when its idle policy enables auto-resume; anything else is
// unavailable. Reading the state and then waking or recording in separate
// calls let a suspend or terminate land in between, recording traffic on a
// VM that was no longer serving it.
//
// left is closed when the VM leaves the RUNNING period that admitted the
// traffic, by suspend, terminate or anything else. It is taken under the
// same lock as the decision, so no change of state can slip between them.
func (s *Service) Admit(region, id string) (marker uint64, left <-chan struct{}, ok bool) {
	vm, found := s.Get(region, id)
	if !found {
		return 0, nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch vm.State {
	case StateRunning:
	case StateSuspended:
		if vm.IdlePolicy == nil || !vm.IdlePolicy.AutoResumeEnabled {
			return 0, nil, false
		}
		s.enterRunningLocked(vm)
	default:
		return 0, nil, false
	}
	vm.LastActivity = s.clock.Now()
	vm.Marker++
	if vm.leftRunning == nil {
		vm.leftRunning = make(chan struct{})
	}
	return vm.Marker, vm.leftRunning, true
}

// Touch records endpoint traffic: it bumps the state marker and resets the
// idle timer's reference point. #12's endpoint stub is the caller; it returns
// the marker so the stub can serve it back.
func (s *Service) Touch(vm *VM) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	vm.LastActivity = s.clock.Now()
	vm.Marker++
	return vm.Marker
}

// LookupEndpoint resolves the VM whose per-VM endpoint hostname this is, for
// the endpoint stub (#12). The region is read out of the hostname —
// <uuid>.lambda-microvm.<region>.on.aws — and only that region is searched,
// so two regions minting the same endpoint uuid could not cross over.
//
// The scan is linear in one region's VMs. A reverse index would be faster and
// would be a second thing to keep in step with every create and delete, which
// for an emulator is the worse trade.
func (s *Service) LookupEndpoint(host string) (region, id string, ok bool) {
	region, shaped := endpointRegion(host)
	if !shaped {
		return "", "", false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	for _, vm := range s.List(region) {
		if strings.EqualFold(vm.Endpoint, host) {
			return region, vm.ID, true
		}
	}
	return "", "", false
}

// IsEndpointHost reports whether a hostname is shaped like a per-VM endpoint,
// whether or not a VM currently answers to it. The endpoint has to claim
// those hosts either way: real AWS answers an unknown endpoint host with the
// same rejection as a token for the wrong VM, so falling through to the
// control-plane mux and getting its 404 would be the wrong answer.
func (s *Service) IsEndpointHost(host string) bool {
	_, shaped := endpointRegion(host)
	return shaped
}

// endpointRegion reads the region out of <uuid>.lambda-microvm.<region>.on.aws
// and reports whether the hostname has that shape at all.
func endpointRegion(host string) (region string, ok bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	parts := strings.Split(host, ".")
	if len(parts) != 5 || parts[1] != "lambda-microvm" || parts[3] != "on" || parts[4] != "aws" {
		return "", false
	}
	return parts[2], true
}

// LookupID finds which region holds a VM, for the endpoint's path-prefix form
// where there is no signed request to read a region out of.
func (s *Service) LookupID(id string) (region string, ok bool) {
	for _, name := range s.store.Regions() {
		if _, found := s.collection(name).Get(id); found {
			return name, true
		}
	}
	return "", false
}

// Status reports what the endpoint stub needs to decide how to answer: the
// VM's state, and whether its idle policy lets endpoint traffic wake it.
func (s *Service) Status(region, id string) (state string, autoResume bool, ok bool) {
	vm, found := s.Get(region, id)
	if !found {
		return "", false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return vm.State, vm.IdlePolicy != nil && vm.IdlePolicy.AutoResumeEnabled, true
}

// HasIngress reports whether a VM runs with the service-managed ingress
// connector of this kind, in its own region. A VM run without ingress
// connectors has the managed HTTP_INGRESS default, as GetMicrovm shows.
// Only the exact managed ARN counts: another region's, or a lookalike name,
// grants nothing.
func (s *Service) HasIngress(region, id, kind string) bool {
	vm, found := s.Get(region, id)
	if !found {
		return false
	}
	want := managedConnector(region, kind)
	s.mu.Lock()
	ingress := vm.Ingress
	s.mu.Unlock()
	if len(ingress) == 0 {
		return kind == "HTTP_INGRESS"
	}
	for _, arn := range ingress {
		if arn == want {
			return true
		}
	}
	return false
}

// RecordTraffic is Touch by id: the endpoint stub has resolved a VM from a
// hostname, not from a signed control-plane request.
func (s *Service) RecordTraffic(region, id string) (marker uint64, ok bool) {
	vm, found := s.Get(region, id)
	if !found {
		return 0, false
	}
	return s.Touch(vm), true
}

// Wake is Resume by id, for the auto-resume path: a SUSPENDED VM whose idle
// policy has autoResumeEnabled comes back when its endpoint is called.
func (s *Service) Wake(region, id string) {
	vm, found := s.Get(region, id)
	if !found {
		return
	}
	s.Resume(vm)
}

// UNRECORDED: terminating-visible — follow-the-model
//
// Terminate walks the VM to TERMINATED through TERMINATING. The recording
// never sampled TERMINATING at a five-second poll, but it is in the enum and
// a faster client can see it, so m80 goes through it rather than jumping.
func (s *Service) Terminate(vm *VM) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.terminateLocked(vm)
}

// HasRunningVMs implements the images package's VMChecker: an image cannot be
// deleted while anything is running off it.
func (s *Service) HasRunningVMs(region, imageArn string) bool {
	return s.HasRunningVMsOn(region, imageArn, "")
}

// HasRunningVMsOn is HasRunningVMs for one version of the image; an empty
// version means any.
func (s *Service) HasRunningVMsOn(region, imageArn, version string) bool {
	vms := s.List(region)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, vm := range vms {
		if vm.ImageArn != imageArn || (version != "" && vm.ImageVersion != version) {
			continue
		}
		if !vm.Terminal() {
			return true
		}
	}
	return false
}

func (s *Service) setStateLocked(vm *VM, state string) {
	if vm.State == StateRunning && state != StateRunning && vm.leftRunning != nil {
		close(vm.leftRunning)
		vm.leftRunning = nil
	}
	vm.State = state
	vm.stateSeq++
}

// enterRunningLocked is the one way into RUNNING, from launch or from resume,
// so the idle timer is armed identically on both paths.
func (s *Service) enterRunningLocked(vm *VM) {
	s.setStateLocked(vm, StateRunning)
	vm.LastActivity = s.clock.Now()
	s.armIdleLocked(vm)
}

func (s *Service) beginSuspendLocked(vm *VM) {
	s.setStateLocked(vm, StateSuspending)
	seq := vm.stateSeq
	s.clock.After(s.Transition, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if vm.stateSeq != seq {
			return
		}
		s.setStateLocked(vm, StateSuspended)
		s.armSuspendCapLocked(vm)
	})
}

func (s *Service) terminateLocked(vm *VM) {
	if vm.State == StateTerminated || vm.State == StateTerminating {
		return
	}
	s.setStateLocked(vm, StateTerminating)
	seq := vm.stateSeq
	s.clock.After(s.Transition, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if vm.stateSeq != seq {
			return
		}
		s.setStateLocked(vm, StateTerminated)
		now := s.clock.Now()
		vm.TerminatedAt = &now
		// UNRECORDED: cap-terminated-reason — reuse-recorded
		// Recorded: a cleanly terminated VM reports exactly this, trailing
		// period included. A VM the suspend cap or the session cap ended
		// reports it too — the service's wording for those paths was never
		// recorded, and guessing a different string would put an invented
		// value on the wire.
		reason := "Success."
		vm.StateReason = &reason
	})
}

// armIdleLocked starts the idle countdown for the VM's current RUNNING
// period. No policy, or no maxIdleDurationSeconds in it, means no idle
// suspend at all.
func (s *Service) armIdleLocked(vm *VM) {
	if vm.IdlePolicy == nil || vm.IdlePolicy.MaxIdleDurationSeconds == nil {
		return
	}
	window := time.Duration(*vm.IdlePolicy.MaxIdleDurationSeconds) * time.Second
	s.armIdleAfterLocked(vm, window, vm.stateSeq)
}

// armIdleAfterLocked schedules the idle check. Because the clock has no
// cancel, traffic does not reset the timer; the timer fires, finds activity
// newer than it expected, and re-arms for the remainder. Same behavior, one
// less thing for the clock to model.
func (s *Service) armIdleAfterLocked(vm *VM, d time.Duration, seq uint64) {
	s.clock.After(d, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if vm.stateSeq != seq || vm.State != StateRunning {
			return
		}
		if vm.IdlePolicy == nil || vm.IdlePolicy.MaxIdleDurationSeconds == nil {
			return
		}
		window := time.Duration(*vm.IdlePolicy.MaxIdleDurationSeconds) * time.Second
		if idle := s.clock.Now().Sub(vm.LastActivity); idle < window {
			s.armIdleAfterLocked(vm, window-idle, seq)
			return
		}
		s.beginSuspendLocked(vm)
	})
}

// armSuspendCapLocked bounds how long a VM may sit in SUSPENDED before the
// service reclaims it.
func (s *Service) armSuspendCapLocked(vm *VM) {
	if vm.IdlePolicy == nil || vm.IdlePolicy.SuspendedDurationSeconds == nil {
		return
	}
	window := time.Duration(*vm.IdlePolicy.SuspendedDurationSeconds) * time.Second
	seq := vm.stateSeq
	s.clock.After(window, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if vm.stateSeq != seq || vm.State != StateSuspended {
			return
		}
		s.terminateLocked(vm)
	})
}

// armSessionCap bounds total session life at the VM's maximum duration,
// eight hours unless the run asked for less. It carries no stateSeq guard:
// unlike the other two it is not scoped to a state, and a VM that suspended
// and resumed six times still dies at the same wall time.
func (s *Service) armSessionCap(vm *VM) {
	s.clock.After(time.Duration(vm.MaximumDurationSeconds)*time.Second, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.terminateLocked(vm)
	})
}

// UsesConnector reports whether a VM that has not finished terminating was
// run with this connector of the caller's. A terminating VM still counts, as
// a terminating VM still counts against an image delete.
func (s *Service) UsesConnector(region, connectorID string) bool {
	vms := s.List(region)
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, vm := range vms {
		if vm.Terminal() {
			continue
		}
		for _, id := range vm.ConnectorIDs {
			if id == connectorID {
				return true
			}
		}
	}
	return false
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// Tags and SetTags implement the tags package's Resource over VM ARNs.
//
// No recorded VM response carries a tags member, so these are stored and
// never surfaced on the wire. That is deliberate: ListTags against a VM ARN
// has to work, and inventing a tags member on GetMicrovm to show them would
// be a divergence on every read.
func (s *Service) Tags(region, arn string) (map[string]string, bool) {
	id, ok := vmIDFromARN(arn)
	if !ok {
		return nil, false
	}
	vm, found := s.Get(region, id)
	if !found {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyTags(vm.Tags), true
}

// copyTags hands out a copy rather than the service's own map.
//
// Returning the live map made a read accessor a write path: a caller that
// ranged over it while SetTags replaced the reference was fine, but one that
// wrote a key wrote VM state with no lock held. Every caller today copies
// before mutating (internal/tags/handlers.go), so nothing was broken — the
// contract was, and it was correct only by the good manners of its one
// consumer. A map this size costs nothing to copy.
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

// UpdateTags reads, changes and writes a VM's tags under one acquisition of
// the lock, so concurrent TagResource calls cannot lose each other's keys.
func (s *Service) UpdateTags(region, arn string, update func(map[string]string) map[string]string) bool {
	id, ok := vmIDFromARN(arn)
	if !ok {
		return false
	}
	vm, found := s.Get(region, id)
	if !found {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	vm.Tags = update(copyTags(vm.Tags))
	return true
}

func vmIDFromARN(arn string) (string, bool) {
	i := strings.LastIndex(arn, ":microvm:")
	if i < 0 {
		return "", false
	}
	return arn[i+len(":microvm:"):], true
}

// Allocated reports the memory currently allocated across non-terminal VMs
// and how many there are, for the account quota check. A terminated VM has
// given its memory back.
func (s *Service) Allocated(region string) (memoryMiB, count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.allocatedLocked(region)
}

// allocatedToLocked is allocatedLocked's memory for one architecture. A VM
// from before architectures were tracked counts as ARM_64, the default.
func (s *Service) allocatedToLocked(region, arch string) (memoryMiB int) {
	for _, vm := range s.List(region) {
		a := vm.Architecture
		if a == "" {
			a = "ARM_64"
		}
		if vm.State != StateTerminated && a == arch {
			memoryMiB += vm.MemoryMiB
		}
	}
	return memoryMiB
}

func (s *Service) allocatedLocked(region string) (memoryMiB, count int) {
	for _, vm := range s.List(region) {
		if vm.State == StateTerminated {
			continue
		}
		memoryMiB += vm.MemoryMiB
		count++
	}
	return memoryMiB, count
}
