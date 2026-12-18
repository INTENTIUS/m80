package images

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/intentius/m80/conformance"
)

// imageRequest is every member of the model's CreateMicrovmImageRequest and
// UpdateMicrovmImageRequest. They differ in two: name and tags are on
// create only, and imageIdentifier is the update's path. requestMembers in
// request_test.go holds this list against the inventory.
type imageRequest struct {
	Name             *string `json:"name"`
	BaseImageArn     *string `json:"baseImageArn"`
	BaseImageVersion *string `json:"baseImageVersion"`
	BuildRoleArn     *string `json:"buildRoleArn"`
	Description      *string `json:"description"`
	CodeArtifact     *struct {
		URI *string `json:"uri"`
	} `json:"codeArtifact"`
	Logging                 *Logging `json:"logging"`
	EgressNetworkConnectors []string `json:"egressNetworkConnectors"`
	CPUConfigurations       []struct {
		Architecture *string `json:"architecture"`
	} `json:"cpuConfigurations"`
	Resources []struct {
		MinimumMemoryInMiB *int `json:"minimumMemoryInMiB"`
	} `json:"resources"`
	AdditionalOsCapabilities []string          `json:"additionalOsCapabilities"`
	Hooks                    *Hooks            `json:"hooks"`
	EnvironmentVariables     map[string]string `json:"environmentVariables"`
	KmsKeyIdentifier         *string           `json:"kmsKeyIdentifier"`
	Tags                     map[string]string `json:"tags"`
	ClientToken              *string           `json:"clientToken"`
}

// Patterns and bounds from the model's shapes. The service matches the whole
// value.
const (
	nonBlankPattern  = `[^\s]+`
	rolePattern      = `arn:aws[a-z\-]*:iam::[0-9]{12}:role/?[a-zA-Z_0-9+=,.@\-_/]+`
	logGroupPattern  = `[a-zA-Z0-9_\-/.#]+`
	logStreamPattern = `[^:*]*`
	kmsPattern       = `(arn:aws[a-z-]*:kms:[a-z0-9-]+:[0-9]{12}:(key|alias)/[a-zA-Z0-9:/_-]+|alias/[a-zA-Z0-9:/_-]+|[a-zA-Z0-9-]+)`
	tagPattern       = `([\p{L}\p{Z}\p{N}_.:/=+\-@]*)`
)

// The model's bounds, read from the embedded inventory so a limit AWS moves
// reaches m80 with `modelwatch -update` and no constant to edit.
var (
	// MaxEnvironmentVariables is EnvironmentVariableMap's max. The developer
	// guide still says 50; the model has said 100 since 2026-11-05, and the
	// model wins.
	_, MaxEnvironmentVariables = model("EnvironmentVariableMap")
	_, maxCreateEgress         = model("CreateMicrovmImageRequestEgressNetworkConnectorsList")
	_, maxUpdateEgress         = model("UpdateMicrovmImageRequestEgressNetworkConnectorsList")
	_, maxResources            = model("ResourcesList")

	nonBlankLen   = span(model("NonBlankString"))
	versionLen    = span(model("Version"))
	roleLen       = span(model("RoleArn"))
	logGroupLen   = span(model("CloudWatchLoggingLogGroupString"))
	logStreamLen  = span(model("CloudWatchLoggingLogStreamString"))
	connectorLen  = span(model("NetworkConnector"))
	portRange     = span(model("HooksPortInteger"))
	runHook       = span(model("MicrovmHooksRunTimeoutInSecondsInteger"))
	resumeHook    = span(model("MicrovmHooksResumeTimeoutInSecondsInteger"))
	suspendHook   = span(model("MicrovmHooksSuspendTimeoutInSecondsInteger"))
	terminateHook = span(model("MicrovmHooksTerminateTimeoutInSecondsInteger"))
	readyHook     = span(model("MicrovmImageHooksReadyTimeoutInSecondsInteger"))
	validateHook  = span(model("MicrovmImageHooksValidateTimeoutInSecondsInteger"))
	envKeyLen     = span(model("EnvironmentVariableKey"))
	envValueLen   = span(model("EnvironmentVariableValue"))
	kmsLen        = span(model("KmsKeyIdentifier"))
	nameLen       = span(model("ImageName"))
	tagKeyLen     = span(model("TagKey"))
	tagValueLen   = span(model("TagValue"))
	createToken   = span(model("CreateMicrovmImageRequestClientTokenString"))
	updateToken   = span(model("UpdateMicrovmImageRequestClientTokenString"))
)

// bounds is one shape's min and max.
type bounds struct{ min, max int }

func model(shape string) (min, max int) { return conformance.Range("Lambda Microvms", shape) }

func span(min, max int) bounds { return bounds{min, max} }

var (
	nonBlankRe  = whole(nonBlankPattern)
	roleRe      = whole(rolePattern)
	logGroupRe  = whole(logGroupPattern)
	logStreamRe = whole(logStreamPattern)
	kmsRe       = whole(kmsPattern)
	tagRe       = whole(tagPattern)
)

func whole(p string) *regexp.Regexp { return regexp.MustCompile(`^(?:` + p + `)$`) }

var (
	hookStates   = []string{"DISABLED", "ENABLED"}
	capabilities = []string{"ALL"}
)

// checker collects failures in the constraint layer's wording. Clients log
// these verbatim, so the wording is part of the contract.
type checker struct{ f []string }

func (c *checker) add(s string) { c.f = append(c.f, s) }

func (c *checker) null(path string) {
	c.add("Value null at '" + path + "' failed to satisfy constraint: Member must not be null")
}

// lengthPattern is the string check. A sensitive value is never quoted.
func (c *checker) str(path string, v *string, min, max int, pattern string, re *regexp.Regexp, sensitive bool) {
	if v == nil {
		return
	}
	value := "Value '" + *v + "' at '" + path + "'"
	if sensitive {
		value = "Value at '" + path + "'"
	}
	if why := stringFailure(*v, min, max, pattern, re); why != "" {
		c.add(value + " failed to satisfy constraint: " + why)
	}
}

func stringFailure(v string, min, max int, pattern string, re *regexp.Regexp) string {
	n := len([]rune(v))
	switch {
	case n < min:
		return "Member must have length greater than or equal to " + strconv.Itoa(min)
	case max > 0 && n > max:
		return "Member must have length less than or equal to " + strconv.Itoa(max)
	case re != nil && !re.MatchString(v):
		return "Member must satisfy regular expression pattern: " + pattern
	}
	return ""
}

func (c *checker) num(path string, v *int, min, max int) {
	if v == nil {
		return
	}
	value := "Value " + strconv.Itoa(*v) + " at '" + path + "'"
	if *v < min {
		c.add(value + " failed to satisfy constraint: Member must have value greater than or equal to " + strconv.Itoa(min))
	} else if *v > max {
		c.add(value + " failed to satisfy constraint: Member must have value less than or equal to " + strconv.Itoa(max))
	}
}

func (c *checker) enum(path string, v *string, set []string) {
	if v == nil {
		return
	}
	for _, s := range set {
		if *v == s {
			return
		}
	}
	c.add(fmt.Sprintf("Value '%s' at '%s' failed to satisfy constraint: Member must satisfy enum value set: [%s]",
		*v, path, strings.Join(set, ", ")))
}

func (c *checker) listMax(path string, n, max int, shown string) {
	if n > max {
		c.add("Value '" + shown + "' at '" + path + "' failed to satisfy constraint: Member must have length less than or equal to " + strconv.Itoa(max))
	}
}

// stringMap checks a map's keys and values. A key that fails is reported in
// the constraint layer's map-key form; a value is reported at its key's path,
// unquoted when the model marks it sensitive.
func (c *checker) stringMap(path string, m map[string]string, maxEntries, keyMin, keyMax int, keyPattern string, keyRe *regexp.Regexp,
	valMax int, valPattern string, valRe *regexp.Regexp, sensitive bool) {
	if m == nil {
		return
	}
	if maxEntries > 0 && len(m) > maxEntries {
		c.add("Value at '" + path + "' failed to satisfy constraint: Member must have length less than or equal to " + strconv.Itoa(maxEntries))
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if why := stringFailure(k, keyMin, keyMax, keyPattern, keyRe); why != "" {
			c.add("Value '" + k + "' at '" + path + "' failed to satisfy constraint: Map keys must satisfy constraint: [" + why + "]")
			continue
		}
		v := m[k]
		c.str(path+"."+k, &v, 0, valMax, valPattern, valRe, sensitive)
	}
}

// constraints checks the request against the model's traits and returns
// every failure, the way the constraint layer in front of the service
// reports them all at once.
//
// The required members come first, in the recorded order, then the name and
// the architectures, as before; the members added after them follow the
// model's member order.
//
// UNRECORDED: image-constraints — follow-the-model
// Only the null and name-pattern failures were seen on the live service.
// Every other bound is a trait on the request's shapes, reported in the
// constraint layer's standard wording as recorded on other operations: list
// and map sizes, string lengths and patterns, enum sets and integer ranges,
// including the hook timeouts (1 to 60 seconds at run time, 1 to 3600 at
// build) and up to 100 environment variables.
func (req *imageRequest) constraints(create bool) []string {
	var c checker
	if req.BaseImageArn == nil {
		c.null("baseImageArn")
	}
	if req.CodeArtifact == nil {
		c.null("codeArtifact")
	}
	if req.BuildRoleArn == nil {
		c.null("buildRoleArn")
	}
	if create && req.Name != nil && !namePattern.MatchString(*req.Name) {
		c.add(fmt.Sprintf(
			"Value '%s' at 'name' failed to satisfy constraint: Member must satisfy regular expression pattern: %s",
			*req.Name, namePatternSource))
	}
	// UNRECORDED: cpu-architecture-invalid — extrapolate
	// A cpuConfigurations entry is checked against the model's
	// CpuConfiguration (architecture required) and Architecture enum, one
	// failure per bad entry, with the list path 1-indexed as the service
	// writes list members.
	for i, cfg := range req.CPUConfigurations {
		path := fmt.Sprintf("cpuConfigurations.%d.member.architecture", i+1)
		if cfg.Architecture == nil {
			c.null(path)
			continue
		}
		c.enum(path, cfg.Architecture, Architectures)
	}

	c.str("baseImageArn", req.BaseImageArn, nonBlankLen.min, nonBlankLen.max, nonBlankPattern, nonBlankRe, false)
	c.str("baseImageVersion", req.BaseImageVersion, versionLen.min, versionLen.max, nonBlankPattern, nonBlankRe, false)
	c.str("buildRoleArn", req.BuildRoleArn, roleLen.min, roleLen.max, rolePattern, roleRe, false)
	if req.CodeArtifact != nil {
		c.str("codeArtifact.uri", req.CodeArtifact.URI, nonBlankLen.min, nonBlankLen.max, nonBlankPattern, nonBlankRe, false)
	}
	if l := req.Logging; l != nil && l.CloudWatch != nil {
		c.str("logging.cloudWatch.logGroup", l.CloudWatch.LogGroup, logGroupLen.min, logGroupLen.max, logGroupPattern, logGroupRe, false)
		c.str("logging.cloudWatch.logStream", l.CloudWatch.LogStream, logStreamLen.min, logStreamLen.max, logStreamPattern, logStreamRe, false)
	}
	maxEgress, token := maxUpdateEgress, updateToken
	if create {
		maxEgress, token = maxCreateEgress, createToken
	}
	c.listMax("egressNetworkConnectors", len(req.EgressNetworkConnectors), maxEgress,
		"["+strings.Join(req.EgressNetworkConnectors, ", ")+"]")
	for i, nc := range req.EgressNetworkConnectors {
		c.str(fmt.Sprintf("egressNetworkConnectors.%d.member", i+1), &nc, connectorLen.min, connectorLen.max, "", nil, false)
	}
	c.listMax("resources", len(req.Resources), maxResources, "resources")
	for i, r := range req.Resources {
		if r.MinimumMemoryInMiB == nil {
			c.null(fmt.Sprintf("resources.%d.member.minimumMemoryInMiB", i+1))
		}
	}
	for i := range req.AdditionalOsCapabilities {
		c.enum(fmt.Sprintf("additionalOsCapabilities.%d.member", i+1), &req.AdditionalOsCapabilities[i], capabilities)
	}
	if h := req.Hooks; h != nil {
		c.num("hooks.port", h.Port, portRange.min, portRange.max)
		if m := h.MicrovmHooks; m != nil {
			for _, hk := range []struct {
				name    string
				state   *string
				timeout *int
				limit   bounds
			}{
				{"run", m.Run, m.RunTimeout, runHook},
				{"resume", m.Resume, m.ResumeTimeout, resumeHook},
				{"suspend", m.Suspend, m.SuspendTimeout, suspendHook},
				{"terminate", m.Terminate, m.TerminateTimeout, terminateHook},
			} {
				c.enum("hooks.microvmHooks."+hk.name, hk.state, hookStates)
				c.num("hooks.microvmHooks."+hk.name+"TimeoutInSeconds", hk.timeout, hk.limit.min, hk.limit.max)
			}
		}
		if m := h.ImageHooks; m != nil {
			c.enum("hooks.microvmImageHooks.ready", m.Ready, hookStates)
			c.num("hooks.microvmImageHooks.readyTimeoutInSeconds", m.ReadyTimeout, readyHook.min, readyHook.max)
			c.enum("hooks.microvmImageHooks.validate", m.Validate, hookStates)
			c.num("hooks.microvmImageHooks.validateTimeoutInSeconds", m.ValidateTimeout, validateHook.min, validateHook.max)
		}
	}
	c.stringMap("environmentVariables", req.EnvironmentVariables, MaxEnvironmentVariables,
		envKeyLen.min, envKeyLen.max, nonBlankPattern, nonBlankRe, envValueLen.max, "", nil, true)
	c.str("kmsKeyIdentifier", req.KmsKeyIdentifier, kmsLen.min, kmsLen.max, kmsPattern, kmsRe, false)
	if create {
		c.str("name", req.Name, nameLen.min, nameLen.max, "", nil, false)
		c.stringMap("tags", req.Tags, 0, tagKeyLen.min, tagKeyLen.max, tagPattern, tagRe, tagValueLen.max, tagPattern, tagRe, false)
	}
	c.str("clientToken", req.ClientToken, token.min, token.max, "", nil, false)
	return c.f
}

// architectures is cpuConfigurations as validated architectures, nil when
// the member was absent.
func (req *imageRequest) architectures() []string {
	if req.CPUConfigurations == nil {
		return nil
	}
	out := make([]string, 0, len(req.CPUConfigurations))
	for _, c := range req.CPUConfigurations {
		if c.Architecture != nil {
			out = append(out, *c.Architecture)
		}
	}
	return out
}

// settings is the request's stored-and-echoed half. Slices and maps are
// copied, so nothing the decoder still holds is shared with service state.
func (req *imageRequest) settings() Settings {
	s := Settings{
		BaseImageVersion: req.BaseImageVersion,
		Logging:          req.Logging,
		Egress:           cloneStrings(req.EgressNetworkConnectors),
		Capabilities:     cloneStrings(req.AdditionalOsCapabilities),
		Hooks:            req.Hooks,
		KmsKey:           req.KmsKeyIdentifier,
	}
	if req.EnvironmentVariables != nil {
		s.Env = make(map[string]string, len(req.EnvironmentVariables))
		for k, v := range req.EnvironmentVariables {
			s.Env[k] = v
		}
	}
	return s
}

func (req *imageRequest) clientToken() string {
	if req.ClientToken == nil {
		return ""
	}
	return *req.ClientToken
}
