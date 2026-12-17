package connectors

import "time"

// AccountID is the account m80 pretends to be. It must equal
// images.AccountID; a test pins that, since two different accounts in one
// emulator's ARNs would be a bug no fixture would catch.
const AccountID = "000000000000"

// The four responses carry four different member sets, and that is the model
// rather than an accident of recording. Create and Delete return the base
// six. Get adds the read-only status members. Update adds the update status
// but not StateReason. Only the list summary carries Type.
//
// Absent means absent, not null: a freshly created connector that has never
// been updated has no LastUpdateStatus in its recorded response at all, so
// emitting one as null would diverge on every read.

// configView renders the configuration union. Only VpcEgressConfiguration
// exists in it today.
func configView(c VpcEgress) map[string]any {
	vpc := map[string]any{
		"SubnetIds":                      strs(c.SubnetIds),
		"SecurityGroupIds":               strs(c.SecurityGroupIds),
		"NetworkProtocol":                c.NetworkProtocol,
		"AssociatedComputeResourceTypes": strs(c.AssociatedComputeResourceTypes),
	}
	if c.ElasticIpType != "" {
		vpc["ElasticIpConfiguration"] = map[string]any{"Type": c.ElasticIpType}
	}
	return map[string]any{"VpcEgressConfiguration": vpc}
}

// base is CreateNetworkConnectorResponse and DeleteNetworkConnectorResponse:
// Arn, Name, Id, Configuration, OperatorRole, State.
//
// Each also carries Version and VersionArn, the latest version's: the model
// adds both to all four responses.
func base(c Connector) map[string]any {
	return map[string]any{
		"Arn":           c.Arn,
		"Name":          c.Name,
		"Id":            c.ID,
		"Configuration": configView(c.Config),
		"OperatorRole":  c.OperatorRole,
		"State":         c.State,
		"Version":       c.Latest(),
		"VersionArn":    c.VersionArn(c.Latest()),
	}
}

// detail is GetNetworkConnectorResponse. Version, StateReasonCode and the
// LastUpdateStatus trio appear only once they have values.
//
// Unqualified, it reports Version as the current version and LatestVersion
// and LatestVersionArn, and no VersionArn: the model says VersionArn is
// populated only for a version-qualified identifier.
func detail(c Connector) map[string]any {
	out := base(c)
	delete(out, "VersionArn")
	out["LatestVersion"] = c.Latest()
	out["LatestVersionArn"] = c.VersionArn(c.Latest())
	putTime(out, "LastModified", c.LastModified)
	putStr(out, "StateReason", c.StateReason)
	putStr(out, "StateReasonCode", c.StateReasonCode)
	putStr(out, "LastUpdateStatus", c.LastUpdateStatus)
	putStr(out, "LastUpdateStatusReason", c.LastUpdateStatusReason)
	putStr(out, "LastUpdateStatusReasonCode", c.LastUpdateStatusReasonCode)
	return out
}

// detailAt is GetNetworkConnectorResponse for a version-qualified identifier:
// that version's configuration, role and state, with VersionArn and Version
// and no LatestVersion members. The status members describe the latest
// update, so only the latest version carries them.
func detailAt(c Connector, n int64) map[string]any {
	if n == c.Latest() {
		out := detail(c)
		delete(out, "LatestVersion")
		delete(out, "LatestVersionArn")
		out["VersionArn"] = c.VersionArn(n)
		return out
	}
	// UNRECORDED: connector-version-last-modified — extrapolate
	// A superseded version never changes, so its LastModified is the moment
	// it was created. No recording shows what AWS reports for one.
	v := c.Versions[n-1]
	out := map[string]any{
		"Arn":           c.Arn,
		"Name":          c.Name,
		"Id":            c.ID,
		"Configuration": configView(v.Config),
		"OperatorRole":  v.OperatorRole,
		"State":         c.VersionState(n),
		"Version":       n,
		"VersionArn":    c.VersionArn(n),
	}
	putTime(out, "LastModified", &v.Created)
	return out
}

// versionSummary is NetworkConnectorVersionSummary.
func versionSummary(c Connector, n int64) map[string]any {
	out := map[string]any{
		"Arn":        c.Arn,
		"VersionArn": c.VersionArn(n),
		"Name":       c.Name,
		"Id":         c.ID,
		"Version":    n,
		"State":      c.VersionState(n),
	}
	if n == c.Latest() {
		putStr(out, "StateReason", c.StateReason)
		putStr(out, "StateReasonCode", c.StateReasonCode)
		putTime(out, "LastModified", c.LastModified)
	}
	if _, ok := out["LastModified"]; !ok {
		out["LastModified"] = c.Versions[n-1].Created.UTC().Format(time.RFC3339)
	}
	return out
}

// updated is UpdateNetworkConnectorResponse: the base plus LastModified and
// the update status, but no StateReason — the model leaves it off this one.
func updated(c Connector) map[string]any {
	out := base(c)
	putTime(out, "LastModified", c.LastModified)
	putStr(out, "LastUpdateStatus", c.LastUpdateStatus)
	putStr(out, "LastUpdateStatusReason", c.LastUpdateStatusReason)
	return out
}

// summary is NetworkConnectorSummary, the only shape carrying Type.
func summary(c Connector) map[string]any {
	out := map[string]any{
		"Arn":              c.Arn,
		"Name":             c.Name,
		"Id":               c.ID,
		"Type":             TypeVpcEgress,
		"State":            c.State,
		"LatestVersion":    c.Latest(),
		"LatestVersionArn": c.VersionArn(c.Latest()),
	}
	putTime(out, "LastModified", c.LastModified)
	return out
}

func putStr(m map[string]any, key string, v *string) {
	if v != nil {
		m[key] = *v
	}
}

func putTime(m map[string]any, key string, v *time.Time) {
	if v != nil {
		m[key] = v.UTC().Format(time.RFC3339)
	}
}

// strs never returns nil, so an empty security group list serializes as []
// rather than null. Zero security groups is legal — the model's minimum is 0.
func strs(s []string) []any {
	out := make([]any, 0, len(s))
	for _, v := range s {
		out = append(out, v)
	}
	return out
}
