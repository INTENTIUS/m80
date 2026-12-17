package connectors

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/intentius/m80/internal/api"
	"github.com/intentius/m80/internal/paging"
)

// Log, when set, receives the diagnostic for deleting a connector in use.
var Log *slog.Logger

func Register(srv *api.Server, svc *Service) {
	h := &handlers{svc: svc}
	srv.Register("CreateNetworkConnector", h.create)
	srv.Register("GetNetworkConnector", h.get)
	srv.Register("ListNetworkConnectors", h.list)
	srv.Register("ListNetworkConnectorVersions", h.listVersions)
	srv.Register("UpdateNetworkConnector", h.update)
	srv.Register("DeleteNetworkConnector", h.delete)
}

type handlers struct{ svc *Service }

type configRequest struct {
	VpcEgressConfiguration *struct {
		SubnetIds                      []string `json:"SubnetIds"`
		SecurityGroupIds               []string `json:"SecurityGroupIds"`
		NetworkProtocol                *string  `json:"NetworkProtocol"`
		AssociatedComputeResourceTypes []string `json:"AssociatedComputeResourceTypes"`
		ElasticIpConfiguration         *struct {
			Type *string `json:"Type"`
		} `json:"ElasticIpConfiguration"`
	} `json:"VpcEgressConfiguration"`
}

type connectorRequest struct {
	Name          *string        `json:"Name"`
	Configuration *configRequest `json:"Configuration"`
	OperatorRole  *string        `json:"OperatorRole"`
	ClientToken   *string        `json:"ClientToken"`
}

func decode(r *http.Request, into any) error {
	raw, err := io.ReadAll(r.Body)
	if err != nil || len(raw) == 0 {
		return err
	}
	return json.Unmarshal(raw, into)
}

// Bad requests come back two different ways, and which one is recorded, not
// inferred.
//
// Constraint violations — list lengths, enum membership, anything the model
// itself pins — are answered by a validation layer in front of the service,
// in AWS's standard "N validation error detected" wording, with the member
// path in camelCase even though the wire members are PascalCase. That layer
// answers ValidationException, which the Lambda Core model does not list as
// an error of any connector operation at all: another model-versus-service
// divergence, and one a client written from the model would never catch.
//
// The four members that are modeled optional and enforced anyway are service
// logic rather than model constraints, and come back as prose.

// validationError is the model-constraint form.
func validationError(w http.ResponseWriter, value, path, constraint string) {
	api.WriteError(w, http.StatusBadRequest, "ValidationException", map[string]any{
		"message": "1 validation error detected: Value '" + value + "' at '" + path +
			"' failed to satisfy constraint: " + constraint,
	})
}

// listValue renders a list the way the recorded validation message does:
// square brackets, comma and space, no quoting of the members.
func listValue(items []string) string { return "[" + strings.Join(items, ", ") + "]" }

func enumConstraint(allowed ...string) string {
	return "Member must satisfy enum value set: [" + strings.Join(allowed, ", ") + "]"
}

// invalidParameter is the service-logic form: prose, lowercase message.
func invalidParameter(w http.ResponseWriter, message string) {
	api.WriteError(w, http.StatusBadRequest, "InvalidParameterValueException",
		map[string]any{"message": message})
}

func notFoundARN(region, identifier string) string {
	if strings.HasPrefix(identifier, "arn:") {
		return identifier
	}
	return "arn:aws:lambda:" + region + ":" + AccountID + ":network-connector:" + identifier
}

// notFound answers with a capital Message, matching Lambda Core's PascalCase
// member style rather than the lowercase message Lambda Microvms uses, and
// echoes the ARN the service built from whatever identifier arrived rather
// than the identifier itself. Both recorded.
func notFound(w http.ResponseWriter, region, identifier string) {
	arn := notFoundARN(region, identifier)
	api.WriteError(w, http.StatusNotFound, "ResourceNotFoundException", map[string]any{
		"Message": "Network connector not found for: " + arn,
	})
}

const vpcPath = "configuration.vpcEgressConfiguration."

// validate runs in two passes, and the order between them is recorded rather
// than chosen.
//
// The too-many-subnets probe sent a body with seventeen subnets and no
// ClientToken, no OperatorRole, no NetworkProtocol and no
// AssociatedComputeResourceTypes — four of the enforced members missing — and
// the service still answered about subnetIds. So the model's constraint layer
// runs first and in full, and only once a request satisfies the model does the
// service's own required-member logic get a look. A client fixing errors one
// at a time therefore sees every constraint violation before it sees the first
// prose message.
func validate(w http.ResponseWriter, req connectorRequest, requireName bool) (VpcEgress, string, bool) {
	var zero VpcEgress
	if !modelConstraints(w, req, requireName) {
		return zero, "", false
	}
	if !requiredMembers(w, req, requireName) {
		return zero, "", false
	}
	cfg := req.Configuration.VpcEgressConfiguration
	out := VpcEgress{
		SubnetIds:                      cfg.SubnetIds,
		SecurityGroupIds:               nonNil(cfg.SecurityGroupIds),
		NetworkProtocol:                *cfg.NetworkProtocol,
		AssociatedComputeResourceTypes: cfg.AssociatedComputeResourceTypes,
	}
	if cfg.ElasticIpConfiguration != nil {
		out.ElasticIpType = *cfg.ElasticIpConfiguration.Type
	}
	return out, *req.OperatorRole, true
}

// modelConstraints checks only what the model itself pins, and only on
// members that are actually present. An absent member has no constraint to
// violate; that is the next pass's business.
func modelConstraints(w http.ResponseWriter, req connectorRequest, requireName bool) bool {
	if requireName && req.Name != nil && len(*req.Name) > MaxName {
		validationError(w, *req.Name, "name",
			"Member must have length less than or equal to "+strconv.Itoa(MaxName))
		return false
	}
	if req.ClientToken != nil && len(*req.ClientToken) > MaxClientToken {
		validationError(w, *req.ClientToken, "clientToken",
			"Member must have length less than or equal to "+strconv.Itoa(MaxClientToken))
		return false
	}
	if req.Configuration == nil || req.Configuration.VpcEgressConfiguration == nil {
		return true // nothing modeled to check; requiredMembers reports it
	}
	cfg := req.Configuration.VpcEgressConfiguration

	if n := len(cfg.SubnetIds); n > MaxSubnets {
		validationError(w, listValue(cfg.SubnetIds), vpcPath+"subnetIds",
			"Member must have length less than or equal to "+strconv.Itoa(MaxSubnets))
		return false
	} else if n < MinSubnets {
		validationError(w, listValue(cfg.SubnetIds), vpcPath+"subnetIds",
			"Member must have length greater than or equal to "+strconv.Itoa(MinSubnets))
		return false
	}
	if len(cfg.SecurityGroupIds) > MaxSecurityGroups {
		validationError(w, listValue(cfg.SecurityGroupIds), vpcPath+"securityGroupIds",
			"Member must have length less than or equal to "+strconv.Itoa(MaxSecurityGroups))
		return false
	}
	if cfg.NetworkProtocol != nil && *cfg.NetworkProtocol != "" &&
		*cfg.NetworkProtocol != ProtocolIPv4 && *cfg.NetworkProtocol != ProtocolDualStack {
		validationError(w, *cfg.NetworkProtocol, vpcPath+"networkProtocol",
			enumConstraint(ProtocolIPv4, ProtocolDualStack))
		return false
	}
	if e := cfg.ElasticIpConfiguration; e != nil {
		// UNRECORDED: connector-elastic-ip-constraints — follow-the-model
		// ElasticIpConfiguration.Type is required and an enum of None and
		// ServiceManaged. Both failures use the constraint layer's recorded
		// wording for other members; neither was recorded for this one.
		path := vpcPath + "elasticIpConfiguration.type"
		if e.Type == nil {
			validationError(w, "null", path, "Member must not be null")
			return false
		}
		if *e.Type != ElasticIpNone && *e.Type != ElasticIpServiceManaged {
			validationError(w, *e.Type, path, enumConstraint(ElasticIpNone, ElasticIpServiceManaged))
			return false
		}
	}
	if len(cfg.AssociatedComputeResourceTypes) > 1 {
		validationError(w, listValue(cfg.AssociatedComputeResourceTypes),
			vpcPath+"associatedComputeResourceTypes",
			"Member must have length less than or equal to 1")
		return false
	}
	if len(cfg.AssociatedComputeResourceTypes) == 1 &&
		cfg.AssociatedComputeResourceTypes[0] != ComputeResourceMicroVM {
		validationError(w, cfg.AssociatedComputeResourceTypes[0],
			vpcPath+"associatedComputeResourceTypes",
			enumConstraint(ComputeResourceMicroVM))
		return false
	}
	return true
}

// requiredMembers is the service's own logic. Four of these five are modeled
// optional and enforced anyway, each recorded live, and each is the sort of
// model-versus-service divergence the freshness watch exists to catch.
func requiredMembers(w http.ResponseWriter, req connectorRequest, requireName bool) bool {
	if requireName && (req.Name == nil || *req.Name == "") {
		invalidParameter(w, "Name is a required field")
		return false
	}
	// The model marks ClientToken optional and even tags it idempotencyToken,
	// which normally means the SDK generates one for you.
	if req.ClientToken == nil || *req.ClientToken == "" {
		invalidParameter(w, "ClientToken is a required field")
		return false
	}
	if req.Configuration == nil || req.Configuration.VpcEgressConfiguration == nil {
		invalidParameter(w, "Configuration must specify VpcEgressConfiguration")
		return false
	}
	cfg := req.Configuration.VpcEgressConfiguration
	if cfg.NetworkProtocol == nil || *cfg.NetworkProtocol == "" {
		invalidParameter(w, "NetworkProtocol cannot be null or empty")
		return false
	}
	if len(cfg.AssociatedComputeResourceTypes) == 0 {
		invalidParameter(w, "AssociatedComputeResourceTypes cannot be null or empty")
		return false
	}
	// The message names NetworkConnectorOperatorRole rather than the member.
	if req.OperatorRole == nil || *req.OperatorRole == "" {
		invalidParameter(w, "NetworkConnectorOperatorRole is required for "+TypeVpcEgress+" connector type")
		return false
	}
	return true
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func (h *handlers) create(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	var req connectorRequest
	if err := decode(r, &req); err != nil {
		invalidParameter(w, "Invalid request body")
		return
	}
	cfg, role, ok := validate(w, req, true)
	if !ok {
		return
	}

	// ClientToken is an idempotency token: the model says a retry with the
	// same one returns the existing connector rather than a duplicate.
	conn, err := h.svc.Create(region, AccountID, *req.Name, role, *req.ClientToken, cfg)
	if err == ErrNameTaken {
		api.WriteError(w, http.StatusConflict, "ResourceConflictException", map[string]any{
			"message": "Network connector " + *req.Name + " already exists",
		})
		return
	}
	if err == ErrConnectorLimit {
		// UNRECORDED: connector-count-limit — follow-the-model
		// The model's error for a create over the account's connector
		// limit is NetworkConnectorLimitExceededException, a 400 with Type
		// and message, rather than the 402 quota error. Never recorded; the
		// message is m80's.
		api.WriteError(w, http.StatusBadRequest, "NetworkConnectorLimitExceededException", map[string]any{
			"Type":    "User",
			"message": "The maximum number of network connectors has been reached for this account.",
		})
		return
	}
	api.WriteJSON(w, http.StatusAccepted, base(h.svc.Snapshot(conn)))
}

func (h *handlers) lookup(w http.ResponseWriter, r *http.Request) (*Connector, bool) {
	region := api.RegionFromRequest(r)
	id := r.PathValue("Identifier")
	conn, ok := h.svc.Get(region, id)
	if !ok {
		notFound(w, region, id)
		return nil, false
	}
	return conn, true
}

func (h *handlers) get(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	id := r.PathValue("Identifier")
	conn, version, qualified, ok := h.svc.Lookup(region, id)
	if !ok {
		notFound(w, region, id)
		return
	}
	snap := h.svc.Snapshot(conn)
	if qualified {
		api.WriteJSON(w, http.StatusOK, detailAt(snap, version))
		return
	}
	api.WriteJSON(w, http.StatusOK, detail(snap))
}

// listVersions pages a connector's versions, oldest first, with Marker and
// MaxItems, and filters on State.
//
// UNRECORDED: connector-versions-list — follow-the-model
// ListNetworkConnectorVersions was never recorded. m80 follows the model:
// the same paging and State filter as ListNetworkConnectors, a connector that
// does not exist is ResourceNotFoundException, and the model's "specify an
// unqualified identifier" is enforced as InvalidParameterValueException, the
// one parameter error the operation lists. The order is m80's: version
// number ascending.
func (h *handlers) listVersions(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	id := r.PathValue("Identifier")
	if _, _, qualified, ok := splitIdentifier(id); ok && qualified {
		invalidParameter(w, "Identifier must not include a version: this operation lists every version of the connector")
		return
	}
	conn, ok := h.svc.Get(region, id)
	if !ok {
		notFound(w, region, id)
		return
	}
	q := r.URL.Query()
	state, perr := paging.Enum(q, "State", StatePending, StateActive, StateInactive, StateFailed, StateDeleting, StateDeleteFailed)
	if perr != nil {
		perr.Write(w)
		return
	}
	snap := h.svc.Snapshot(conn)
	var matched []int64
	for n := int64(1); n <= snap.Latest(); n++ {
		if state == "" || snap.VersionState(n) == state {
			matched = append(matched, n)
		}
	}
	page, next, perr := paging.Slice(q, paging.Names{Max: "MaxItems", Token: "Marker"}, 100, "ListNetworkConnectorVersions|"+region+"|"+snap.ID+"|"+state, matched,
		// Versions by number, ascending (list-sort-order).
		paging.Num)
	if perr != nil {
		if perr.Kind == paging.BadToken {
			invalidParameter(w, perr.Message)
			return
		}
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, n := range page {
		items = append(items, versionSummary(snap, n))
	}
	body := map[string]any{"NetworkConnectorVersions": items}
	if next != "" {
		body["NextMarker"] = next
	}
	api.WriteJSON(w, http.StatusOK, body)
}

// list pages with Marker and MaxItems, and filters on State. The model's
// NextMarker is omitted on the last page rather than sent as null: the
// recorded response, a single page, omits it entirely, and a client looping
// until the marker is absent would otherwise loop forever on a null.
func (h *handlers) list(w http.ResponseWriter, r *http.Request) {
	region := api.RegionFromRequest(r)
	q := r.URL.Query()
	state, perr := paging.Enum(q, "State", StatePending, StateActive, StateInactive, StateFailed, StateDeleting, StateDeleteFailed)
	if perr != nil {
		perr.Write(w)
		return
	}
	var matched []Connector
	for _, c := range h.svc.Snapshots(region) {
		if state == "" || c.State == state {
			matched = append(matched, c)
		}
	}
	page, next, perr := paging.Slice(q, paging.Names{Max: "MaxItems", Token: "Marker"}, 100, "ListNetworkConnectors|"+region+"|"+state, matched,
		// Connectors by name, then id (list-sort-order).
		func(c Connector) string { return c.Name + "\x00" + c.ID })
	if perr != nil {
		if perr.Kind == paging.BadToken {
			// UNRECORDED: list-bad-marker — follow-the-model
			// A stale or malformed Marker is the model's
			// InvalidParameterValueException. The constraint-layer failures
			// (MaxItems range, State enum) stay ValidationException, as
			// recorded for the other connector constraints.
			invalidParameter(w, perr.Message)
			return
		}
		perr.Write(w)
		return
	}
	items := make([]any, 0, len(page))
	for _, c := range page {
		items = append(items, summary(c))
	}
	body := map[string]any{"NetworkConnectors": items}
	if next != "" {
		body["NextMarker"] = next
	}
	api.WriteJSON(w, http.StatusOK, body)
}

// refusePinned answers a version-qualified identifier on an operation that
// acts on the whole connector.
//
// UNRECORDED: connector-pinned-refusal — follow-the-model
// UpdateNetworkConnector and DeleteNetworkConnector change the connector, not
// a version, so a pinned ARN names nothing they can act on. m80 refuses it
// with InvalidParameterValueException, as ListNetworkConnectorVersions does,
// rather than dropping the suffix and acting on the whole connector. Never
// recorded; the message is m80's.
func refusePinned(w http.ResponseWriter, r *http.Request) bool {
	if _, _, qualified, ok := splitIdentifier(r.PathValue("Identifier")); ok && qualified {
		invalidParameter(w, "Identifier must not include a version: this operation acts on the whole connector")
		return true
	}
	return false
}

func (h *handlers) update(w http.ResponseWriter, r *http.Request) {
	if refusePinned(w, r) {
		return
	}
	conn, ok := h.lookup(w, r)
	if !ok {
		return
	}
	var req connectorRequest
	if err := decode(r, &req); err != nil {
		invalidParameter(w, "Invalid request body")
		return
	}
	// Update does not take a Name; the model marks only Identifier required.
	cfg, role, ok := validate(w, req, false)
	if !ok {
		return
	}
	if err := h.svc.Update(conn, &cfg, role); err == ErrDeleting {
		api.WriteError(w, http.StatusConflict, "ResourceConflictException", map[string]any{
			"message": "Network connector " + h.svc.Snapshot(conn).ID + " is being deleted and cannot be updated",
		})
		return
	}
	api.WriteJSON(w, http.StatusAccepted, updated(h.svc.Snapshot(conn)))
}

func (h *handlers) delete(w http.ResponseWriter, r *http.Request) {
	if refusePinned(w, r) {
		return
	}
	conn, ok := h.lookup(w, r)
	if !ok {
		return
	}
	// UNRECORDED: connector-delete-in-use — follow-the-model
	// A connector a VM still uses is deleted anyway. The model's documentation
	// for DeleteNetworkConnector says to make sure nothing uses one first,
	// "as they will lose VPC egress connectivity immediately": the service
	// does not refuse. The diagnostic log is m80's own, and says which.
	if snap := h.svc.Snapshot(conn); h.svc.InUse(snap.Region, snap.ID) && Log != nil {
		Log.Warn("deleting a network connector a running MicroVM still uses; the service does not refuse this, and the VM loses its VPC egress",
			"connector", snap.ID, "region", snap.Region)
	}
	h.svc.Delete(conn)
	api.WriteJSON(w, http.StatusAccepted, base(h.svc.Snapshot(conn)))
}
