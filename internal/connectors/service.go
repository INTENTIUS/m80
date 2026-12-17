package connectors

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/intentius/m80/internal/clock"
	"github.com/intentius/m80/internal/store"
)

type Service struct {
	clock clock.Clock
	store *store.Store

	// Transition is one hop of the connector state machine: PENDING to
	// ACTIVE, DELETING to gone.
	Transition time.Duration

	// Users, when set, is asked whether a VM still uses a connector. Set once
	// at startup, before any request.
	Users Users

	// Quota, when set, caps how many connectors a Region holds. Off unless
	// a tester sets it; checked under mu with the create it guards.
	Quota interface {
		AllowNetworkConnector(current int) bool
	}

	mu sync.Mutex
	// failNext arms the injection lever, keyed by connector name so one
	// failing connector does not poison a suite running several. Same shape
	// as the images build lever, for the same reason.
	failNext map[string]string // name -> reason code
}

func NewService(c clock.Clock, s *store.Store, transition time.Duration) *Service {
	return &Service{clock: c, store: s, Transition: transition, failNext: map[string]string{}}
}

func (s *Service) collection(region string) *store.Collection[*Connector] {
	return store.CollectionOf[*Connector](s.store.Region(region), "network-connectors")
}

// FailNext arms the injection lever: the next connector created with this
// name settles into FAILED carrying the given reason code, instead of ACTIVE.
//
// The seven reason codes are the point. Each is a realistic VPC failure that
// a test cannot provoke against real AWS on demand — you cannot ask EC2 to
// run a subnet out of addresses — so an emulator that cannot produce them
// leaves the consumer's whole error-handling path untested.
func (s *Service) FailNext(name, reasonCode string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failNext[name] = reasonCode
}

func (s *Service) takeFailFlagLocked(name string) (string, bool) {
	code, ok := s.failNext[name]
	if ok {
		delete(s.failNext, name)
	}
	return code, ok
}

// Get resolves a connector by id, name or ARN. The model's identifier shape
// admits all three, so a client that kept the ARN from create can read back
// with it. Get names the connector and drops any version suffix, so callers that act
// on the whole connector must refuse a pinned identifier first; Lookup honours it.
func (s *Service) Get(region, identifier string) (*Connector, bool) {
	base, _, _, ok := splitIdentifier(identifier)
	if !ok {
		return nil, false
	}
	return s.byBase(region, base)
}

func (s *Service) byBase(region, base string) (*Connector, bool) {
	c := s.collection(region)
	if conn, ok := c.Get(base); ok {
		return conn, true
	}
	for _, key := range c.Keys() {
		if conn, ok := c.Get(key); ok && conn.Name == base {
			return conn, true
		}
	}
	return nil, false
}

const arnMarker = ":network-connector:"

// splitIdentifier separates an identifier into the connector it names and the
// version it pins. Only an ARN can pin one: the model's version suffix is
// ":" and a number from 1, and ids and names have no colon. ok is false for
// a suffix that is not such a number, which names nothing.
func splitIdentifier(identifier string) (base string, version int64, qualified, ok bool) {
	i := strings.LastIndex(identifier, arnMarker)
	if i < 0 {
		return identifier, 0, false, true
	}
	tail := identifier[i+len(arnMarker):]
	j := strings.LastIndex(tail, ":")
	if j < 0 {
		return tail, 0, false, true
	}
	digits := tail[j+1:]
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil || digits[0] < '1' || digits[0] > '9' {
		return "", 0, false, false
	}
	return tail[:j], n, true, true
}

// Lookup is Get with the version: version is 0 and qualified false for an
// unqualified identifier. found is false when the connector is missing or the
// pinned version does not exist.
func (s *Service) Lookup(region, identifier string) (conn *Connector, version int64, qualified, found bool) {
	base, version, qualified, ok := splitIdentifier(identifier)
	if !ok {
		return nil, 0, false, false
	}
	conn, ok = s.byBase(region, base)
	if !ok {
		return nil, 0, false, false
	}
	if qualified && version > s.Snapshot(conn).Latest() {
		return nil, 0, false, false
	}
	return conn, version, qualified, true
}

// ByName finds a connector by name, for the create-time uniqueness check.
func (s *Service) ByName(region, name string) (*Connector, bool) {
	c := s.collection(region)
	for _, key := range c.Keys() {
		if conn, ok := c.Get(key); ok && conn.Name == name {
			return conn, true
		}
	}
	return nil, false
}

// List returns connectors sorted by id so responses are stable.
func (s *Service) List(region string) []*Connector {
	c := s.collection(region)
	keys := c.Keys()
	sortStrings(keys)
	out := make([]*Connector, 0, len(keys))
	for _, k := range keys {
		if conn, ok := c.Get(k); ok {
			out = append(out, conn)
		}
	}
	return out
}

// Snapshot copies a connector's mutable state under the lock, so a handler
// renders one consistent view rather than reading fields a transition is
// midway through changing. Same reasoning as the vms package.
func (s *Service) Snapshot(conn *Connector) Connector {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *conn
}

// Snapshots is List with every connector copied under one acquisition.
func (s *Service) Snapshots(region string) []Connector {
	conns := s.List(region)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Connector, 0, len(conns))
	for _, c := range conns {
		out = append(out, *c)
	}
	return out
}

// Create makes a connector in PENDING and schedules it to ACTIVE, or to
// FAILED when the injection lever is armed for its name.
//
// The name check and the publish happen under one acquisition of the lock:
// checked first and created after, concurrent creates of one name each
// passed the check and made duplicates. A connector of the same name and the
// same ClientToken is a retry, and is returned as it is; another token is
// ErrNameTaken.
func (s *Service) Create(region, account, name, operatorRole, clientToken string, cfg VpcEgress) (*Connector, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, found := s.ByName(region, name); found {
		if existing.ClientToken == clientToken {
			return existing, nil
		}
		return nil, ErrNameTaken
	}
	if s.Quota != nil && !s.Quota.AllowNetworkConnector(len(s.collection(region).Keys())) {
		return nil, ErrConnectorLimit
	}
	id := "nc-" + newUUID()
	conn := &Connector{
		ID:           id,
		Region:       region,
		Account:      account,
		Name:         name,
		Arn:          "arn:aws:lambda:" + region + ":" + account + ":network-connector:" + id,
		OperatorRole: operatorRole,
		Config:       cfg,
		State:        StatePending,
		ClientToken:  clientToken,
		Versions:     []Version{{Number: 1, Config: cfg, OperatorRole: operatorRole, Created: s.clock.Now()}},
	}
	s.collection(region).Put(id, conn)

	code, injected := s.takeFailFlagLocked(name)
	s.clock.After(s.Transition, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if conn.State != StatePending {
			return
		}
		now := s.clock.Now()
		conn.LastModified = &now
		if injected {
			conn.State = StateFailed
			reason := "Connector failed by m80 failure injection"
			conn.StateReason = &reason
			c := code
			conn.StateReasonCode = &c
			return
		}
		conn.State = StateActive
		// Recorded on the first read of a freshly created connector.
		reason := "Initial creation"
		conn.StateReason = &reason
	})
	return conn, nil
}

// Refusals from the locked methods. The handler maps each to its answer.
var (
	ErrNameTaken = errors.New("network connector name taken")
	ErrDeleting  = errors.New("network connector is deleting")
	// ErrConnectorLimit is a create over the connectors quota.
	ErrConnectorLimit = errors.New("network connector limit reached")
)

// Update replaces the configuration. The model says the update carries the
// full VpcEgressConfiguration and replaces what was there, so this is not a
// merge.
//
// UNRECORDED: connector-update-reason — omit
//
// The recorded LastUpdateStatusReason is "No configuration changes detected",
// which the live service answered to an update that changed nothing. m80
// reports it the same way when the incoming configuration equals the stored
// one, and reports a plain success otherwise — the service's wording for a
// real change was never recorded, so the alternative is inventing one.
//
// A connector already DELETING is refused with ErrDeleting, checked under the
// same lock as the change.
func (s *Service) Update(conn *Connector, cfg *VpcEgress, operatorRole string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn.State == StateDeleting {
		return ErrDeleting
	}

	unchanged := cfg == nil || sameConfig(conn.Config, *cfg)
	roleChanged := operatorRole != "" && operatorRole != conn.OperatorRole
	if cfg != nil {
		conn.Config = *cfg
	}
	if operatorRole != "" {
		conn.OperatorRole = operatorRole
	}
	now := s.clock.Now()
	// UNRECORDED: connector-version-noop — follow-the-model
	// Each configuration change makes a new version; an update that changes
	// nothing returns the current one ("a no-op update returns the current
	// version number", UpdateNetworkConnectorResponse). A changed operator
	// role counts as a change: it is a member of the version.
	if !unchanged || roleChanged {
		conn.Versions = append(conn.Versions, Version{
			Number: conn.Latest() + 1, Config: conn.Config, OperatorRole: conn.OperatorRole, Created: now,
		})
	}
	conn.LastModified = &now

	status := UpdateSuccessful
	conn.LastUpdateStatus = &status
	reason := "Configuration updated"
	if unchanged {
		reason = "No configuration changes detected"
	}
	conn.LastUpdateStatusReason = &reason
	return nil
}

// Delete moves the connector to DELETING and schedules its removal. The
// delete is asynchronous and answers 202, which is why the connector stays
// readable through the window.
func (s *Service) Delete(conn *Connector) {
	s.mu.Lock()
	if conn.State == StateDeleting {
		s.mu.Unlock()
		return
	}
	conn.State = StateDeleting
	now := s.clock.Now()
	conn.LastModified = &now
	region, id := conn.Region, conn.ID
	s.mu.Unlock()

	s.clock.After(s.Transition, func() {
		s.mu.Lock()
		gone := conn.State == StateDeleting
		s.mu.Unlock()
		if gone {
			s.collection(region).Delete(id)
		}
	})
}

// Users is what connectors needs from vms: whether a VM still uses one of
// the caller's connectors.
type Users interface {
	UsesConnector(region, connectorID string) bool
}

// InUse reports whether a VM that has not finished terminating was run with
// this connector. Managed connectors are service-owned ARNs rather than
// entries in this collection, so only the caller's own ones are counted.
func (s *Service) InUse(region, id string) bool {
	return s.Users != nil && s.Users.UsesConnector(region, id)
}

// ResolveConnector implements the vms package's ConnectorResolver: the id of
// the connector this identifier names, and the state of the version it names.
// An ARN pinned to a version names that version; any other identifier names
// the latest. found is false for a connector or version that does not exist.
//
// A DELETING connector is not found: it is on its way out, and a VM run with
// it would outlive it.
func (s *Service) ResolveConnector(region, identifier string) (id, state string, found bool) {
	conn, version, qualified, ok := s.Lookup(region, identifier)
	if !ok {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if conn.State == StateDeleting {
		return "", "", false
	}
	if !qualified {
		version = conn.Latest()
	}
	return conn.ID, conn.VersionState(version), true
}

// ConnectorARN is the ARN the not-found message names: the identifier itself
// when it is one, else the ARN the service builds around it. Recorded.
func (s *Service) ConnectorARN(region, identifier string) string {
	return notFoundARN(region, identifier)
}

func sameConfig(a, b VpcEgress) bool {
	return a.NetworkProtocol == b.NetworkProtocol && a.ElasticIpType == b.ElasticIpType &&
		sameStrings(a.SubnetIds, b.SubnetIds) &&
		sameStrings(a.SecurityGroupIds, b.SecurityGroupIds) &&
		sameStrings(a.AssociatedComputeResourceTypes, b.AssociatedComputeResourceTypes)
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("connectors: no entropy: " + err.Error())
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return strings.Join([]string{h[0:8], h[8:12], h[12:16], h[16:20], h[20:32]}, "-")
}

// Tags and SetTags implement the tags package's Resource over connector ARNs.
// As with VMs, no recorded connector response carries a tags member, so they
// are stored and never surfaced.
func (s *Service) Tags(region, arn string) (map[string]string, bool) {
	if !strings.Contains(arn, ":network-connector:") {
		return nil, false
	}
	conn, ok := s.Get(region, arn)
	if !ok {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyTags(conn.Tags), true
}

// copyTags hands out a copy rather than the service's own map — see the same
// function in internal/vms for why a read accessor returning the live map is
// a write path nobody asked for.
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

// UpdateTags reads, changes and writes a connector's tags under one
// acquisition of the lock, so concurrent TagResource calls cannot lose each
// other's keys. A connector removed between the lookup and the lock reports
// false, as a miss.
func (s *Service) UpdateTags(region, arn string, update func(map[string]string) map[string]string) bool {
	if !strings.Contains(arn, ":network-connector:") {
		return false
	}
	conn, ok := s.Get(region, arn)
	if !ok {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if current, still := s.Get(region, arn); !still || current != conn {
		return false
	}
	conn.Tags = update(copyTags(conn.Tags))
	return true
}
