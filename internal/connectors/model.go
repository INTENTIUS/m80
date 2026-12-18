// Package connectors implements network connectors, which belong to the
// Lambda Core service rather than Lambda Microvms: a different model, a
// different API version, and the /2026-04-04/ URI family. One m80 process
// serves both because both sign as lambda.
//
// Four members are modeled optional and enforced anyway. ClientToken,
// OperatorRole, NetworkProtocol and AssociatedComputeResourceTypes are all
// required in practice, each recorded live, and each is the sort of
// model-versus-service divergence the freshness watch (#19) exists to catch.
// A client written from the model alone gets four 400s in a row.
package connectors

import (
	"strconv"
	"time"

	"github.com/intentius/m80/conformance"
)

// NetworkConnectorState.
const (
	StatePending      = "PENDING"
	StateActive       = "ACTIVE"
	StateInactive     = "INACTIVE"
	StateFailed       = "FAILED"
	StateDeleting     = "DELETING"
	StateDeleteFailed = "DELETE_FAILED"
)

// NetworkConnectorLastUpdateStatus.
const (
	UpdateSuccessful = "Successful"
	UpdateFailed     = "Failed"
	UpdateInProgress = "InProgress"
)

// TypeVpcEgress is the only member of NetworkConnectorType. It appears on the
// list summary and nowhere else — recorded, and the model agrees: Type is on
// NetworkConnectorSummary but on none of the single-connector responses.
const TypeVpcEgress = "VPC_EGRESS"

// ComputeResourceMicroVM is the only member of ComputeResourceType. The model
// names it generically, which reads as connectors being shared plumbing for
// whatever Lambda compute kinds come next.
const ComputeResourceMicroVM = "MicroVm"

// ReasonCodes is NetworkConnectorStateReasonCode, shared verbatim with
// NetworkConnectorLastUpdateStatusReasonCode.
//
// Every one of these is a realistic failure m80 can inject without inventing
// anything, and KubeMicroVM's MicroVMNetwork reconciler has visible handling
// to exercise against them.
var ReasonCodes = []string{
	"DisallowedByVpcEncryptionControl",
	"Ec2RequestLimitExceeded",
	"InsufficientRolePermissions",
	"InternalError",
	"InvalidSecurityGroup",
	"InvalidSubnet",
	"SubnetOutOfIPAddresses",
}

// ValidReasonCode reports whether s is one of them.
func ValidReasonCode(s string) bool {
	for _, c := range ReasonCodes {
		if c == s {
			return true
		}
	}
	return false
}

// NetworkProtocol enum.
const (
	ProtocolIPv4      = "IPv4"
	ProtocolDualStack = "DualStack"
)

// The bounds are the model's, read from the embedded inventory rather than
// written here, so a limit AWS raises (security groups went from 5 to 16 on
// 2026-10-12) arrives with `modelwatch -update`.
var (
	_, MaxClientToken                    = bounds("ClientTokenString")
	_, MaxName                           = bounds("NetworkConnectorName")
	MinSubnets, MaxSubnets               = bounds("NetworkConnectorSubnetIds")
	MinSecurityGroups, MaxSecurityGroups = bounds("NetworkConnectorSecurityGroupIds")
)

func bounds(shape string) (min, max int) {
	min, max, ok := conformance.Bounds("Lambda Core", shape)
	if !ok {
		panic("connectors: the inventory has no bounds for " + shape)
	}
	return min, max
}

// VpcEgress is the only member of the NetworkConnectorConfiguration union.
type VpcEgress struct {
	SubnetIds                      []string
	SecurityGroupIds               []string
	NetworkProtocol                string
	AssociatedComputeResourceTypes []string

	// ElasticIpType is ElasticIpConfiguration.Type, "" when the member was
	// not sent. "None" and an absent member are different stored values: the
	// guide says a change to None still makes a new version.
	ElasticIpType string
}

// ElasticIpType enum.
const (
	ElasticIpNone           = "None"
	ElasticIpServiceManaged = "ServiceManaged"
)

// Connector is one network connector.
//
// The optional-and-absent members are pointers rather than zero values
// because the recorded responses omit them entirely rather than sending null.
// A freshly created connector that has never been updated carries no
// LastUpdateStatus at all, and emitting one as null would be a divergence on
// every read.
type Connector struct {
	ID           string
	Region       string
	Account      string
	Name         string
	Arn          string
	OperatorRole string
	Config       VpcEgress
	State        string
	ClientToken  string

	// Tags is set through the tags API and never reaches the wire; no
	// recorded connector response carries a tags member.
	Tags map[string]string

	StateReason     *string
	StateReasonCode *string
	LastModified    *time.Time

	LastUpdateStatus           *string
	LastUpdateStatusReason     *string
	LastUpdateStatusReasonCode *string

	// Versions holds every version, oldest first, numbered from 1. Config
	// and OperatorRole are always the latest version's.
	Versions []Version
}

// Version is one immutable version of a connector: what a configuration
// change makes, and what a version-qualified ARN pins.
type Version struct {
	Number       int64
	Config       VpcEgress
	OperatorRole string
	Created      time.Time
}

// Latest is the newest version's number.
func (c Connector) Latest() int64 { return int64(len(c.Versions)) }

// VersionArn is the qualified ARN of version n.
func (c Connector) VersionArn(n int64) string { return c.Arn + ":" + strconv.FormatInt(n, 10) }

// VersionState is the state of version n. The latest version is the
// connector's own state; an earlier one is ACTIVE until the connector is
// being deleted, which takes every version with it.
//
// UNRECORDED: connector-version-state — extrapolate
// The model gives each version a State and says nothing of how it moves. An
// update leaves the connector ACTIVE and existing workloads undisturbed, so
// a superseded version stays ACTIVE and runnable.
func (c Connector) VersionState(n int64) string {
	if n == c.Latest() || c.State == StateDeleting || c.State == StateDeleteFailed {
		return c.State
	}
	return StateActive
}
