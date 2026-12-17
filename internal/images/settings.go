package images

// Settings is the half of a create or update request that m80 only stores
// and echoes: nothing it does depends on them, but a client that set one
// reads it back from the create, update and version responses, and drift
// detection compares what it reads with what it sent.
//
// A Settings value is never changed after the request is parsed; an update
// replaces the image's whole Settings. So a snapshot can share the maps and
// pointers inside it, and clone copies the slices and maps only so that no
// caller can write through a snapshot into service state.
type Settings struct {
	// BaseImageVersion is the request's, as sent. nil when the request had
	// none, which the service answers with the recorded "1.0".
	BaseImageVersion *string
	Logging          *Logging
	// Egress is egressNetworkConnectors as sent. nil when the request had
	// none, which the service answers with the managed INTERNET_EGRESS
	// connector, recorded.
	Egress       []string
	Capabilities []string
	Hooks        *Hooks
	// Env is environmentVariables. The model marks the values sensitive: they
	// are returned to the caller, as the model's outputs carry them, and they
	// appear in no error message and no log line.
	Env    map[string]string
	KmsKey *string
}

func (s Settings) clone() Settings {
	c := s
	c.Egress = cloneStrings(s.Egress)
	c.Capabilities = cloneStrings(s.Capabilities)
	if s.Env != nil {
		c.Env = make(map[string]string, len(s.Env))
		for k, v := range s.Env {
			c.Env[k] = v
		}
	}
	return c
}

// Logging is the model's Logging union, rendered with only the member that
// was sent.
type Logging struct {
	Disabled   *struct{}          `json:"disabled,omitempty"`
	CloudWatch *CloudWatchLogging `json:"cloudWatch,omitempty"`
}

type CloudWatchLogging struct {
	LogGroup  *string `json:"logGroup,omitempty"`
	LogStream *string `json:"logStream,omitempty"`
}

// Hooks is the model's Hooks structure. Members that were not sent are not
// filled in with defaults: the model names none.
type Hooks struct {
	Port         *int               `json:"port,omitempty"`
	MicrovmHooks *MicrovmHooks      `json:"microvmHooks,omitempty"`
	ImageHooks   *MicrovmImageHooks `json:"microvmImageHooks,omitempty"`
}

type MicrovmHooks struct {
	Run              *string `json:"run,omitempty"`
	RunTimeout       *int    `json:"runTimeoutInSeconds,omitempty"`
	Resume           *string `json:"resume,omitempty"`
	ResumeTimeout    *int    `json:"resumeTimeoutInSeconds,omitempty"`
	Suspend          *string `json:"suspend,omitempty"`
	SuspendTimeout   *int    `json:"suspendTimeoutInSeconds,omitempty"`
	Terminate        *string `json:"terminate,omitempty"`
	TerminateTimeout *int    `json:"terminateTimeoutInSeconds,omitempty"`
}

type MicrovmImageHooks struct {
	Ready           *string `json:"ready,omitempty"`
	ReadyTimeout    *int    `json:"readyTimeoutInSeconds,omitempty"`
	Validate        *string `json:"validate,omitempty"`
	ValidateTimeout *int    `json:"validateTimeoutInSeconds,omitempty"`
}

// recordedBaseImageVersion is what the service answered for a create that
// named no baseImageVersion, recorded on 2026-07-30.
const recordedBaseImageVersion = "1.0"

// render adds the settings to a create, update or version body.
//
// UNRECORDED: image-request-echo — follow-the-model
// Every recorded image response came from a request that set none of these,
// so each answered null, the managed egress connector, or "1.0". A member
// that was sent comes back as sent, as the model's output shapes carry it.
// kmsKeyIdentifier is added only when sent: it is newer than every
// recording, and a recorded body never carried it.
func (s Settings) render(body map[string]any, region string) {
	body["baseImageVersion"] = recordedBaseImageVersion
	if s.BaseImageVersion != nil {
		body["baseImageVersion"] = *s.BaseImageVersion
	}
	body["logging"] = nil
	if s.Logging != nil {
		body["logging"] = s.Logging
	}
	body["egressNetworkConnectors"] = []any{managedConnectorARN(region, "INTERNET_EGRESS")}
	if s.Egress != nil {
		body["egressNetworkConnectors"] = s.Egress
	}
	body["additionalOsCapabilities"] = nil
	if s.Capabilities != nil {
		body["additionalOsCapabilities"] = s.Capabilities
	}
	body["hooks"] = nil
	if s.Hooks != nil {
		body["hooks"] = s.Hooks
	}
	body["environmentVariables"] = nil
	if s.Env != nil {
		body["environmentVariables"] = s.Env
	}
	if s.KmsKey != nil {
		body["kmsKeyIdentifier"] = *s.KmsKey
	}
}
