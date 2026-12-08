package livecall

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/pion/webrtc/v4"
)

// ErrInvalidICE marks a bad ice_servers / ice_transport_policy value. Its messages
// never include usernames or credentials.
var ErrInvalidICE = errors.New("invalid ICE configuration")

// ErrRelayUnavailable means ice_transport_policy "relay" was requested but no TURN
// relay could be allocated (server unreachable or credentials rejected/expired).
var ErrRelayUnavailable = errors.New("TURN relay unavailable")

// ICEServer is one STUN/TURN server for GoWA's side of the browser connection.
type ICEServer struct {
	URLs       []string `json:"urls"`
	Username   string   `json:"username,omitempty"`
	Credential string   `json:"credential,omitempty"`
}

// String redacts the username and credential.
func (s ICEServer) String() string {
	if s.Username != "" || s.Credential != "" {
		return fmt.Sprintf("{urls=%v credential=[redacted]}", s.URLs)
	}
	return fmt.Sprintf("{urls=%v}", s.URLs)
}

// GoString keeps %#v from printing credentials.
func (s ICEServer) GoString() string { return s.String() }

// MediaOptions configures ICE for one browser connection. A zero value keeps the
// default behavior (host candidates, optional WHATSAPP_CALL_AUDIO_ICE_IPS/PORT).
type MediaOptions struct {
	ICEServers []ICEServer
	RelayOnly  bool
}

// String is safe to log: it reports only URLs and the policy.
func (o MediaOptions) String() string {
	policy := "all"
	if o.RelayOnly {
		policy = "relay"
	}
	return fmt.Sprintf("ice_servers=%v policy=%s", o.ICEServers, policy)
}

// GoString keeps %#v from printing credentials.
func (o MediaOptions) GoString() string { return o.String() }

// NewMediaOptions validates servers and policy ("", "all" or "relay"). When servers is
// empty it falls back to WHATSAPP_CALL_ICE_SERVERS / WHATSAPP_CALL_ICE_TRANSPORT_POLICY.
func NewMediaOptions(servers []ICEServer, policy string) (MediaOptions, error) {
	if len(servers) == 0 {
		env, err := envICEServers()
		if err != nil {
			return MediaOptions{}, err
		}
		servers = env
		if strings.TrimSpace(policy) == "" {
			policy = config.WhatsappCallICETransportPolicy
		}
	}
	var opts MediaOptions
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "", "all":
	case "relay":
		opts.RelayOnly = true
	default:
		return MediaOptions{}, fmt.Errorf("%w: ice_transport_policy must be \"all\" or \"relay\"", ErrInvalidICE)
	}
	for i, s := range servers {
		if len(s.URLs) == 0 {
			return MediaOptions{}, fmt.Errorf("%w: ice_servers[%d].urls is empty", ErrInvalidICE, i)
		}
		turn := false
		for _, u := range s.URLs {
			scheme, _, _ := strings.Cut(strings.TrimSpace(u), ":")
			switch strings.ToLower(scheme) {
			case "stun", "stuns":
			case "turn", "turns":
				turn = true
			default:
				return MediaOptions{}, fmt.Errorf("%w: ice_servers[%d] has a URL that is not stun:, turn: or turns:", ErrInvalidICE, i)
			}
		}
		if turn && (s.Username == "" || s.Credential == "") {
			return MediaOptions{}, fmt.Errorf("%w: ice_servers[%d] is a TURN server without username/credential", ErrInvalidICE, i)
		}
	}
	if opts.RelayOnly && !hasTURN(servers) {
		return MediaOptions{}, fmt.Errorf("%w: ice_transport_policy \"relay\" needs at least one TURN server", ErrInvalidICE)
	}
	opts.ICEServers = servers
	return opts, nil
}

func hasTURN(servers []ICEServer) bool {
	for _, s := range servers {
		for _, u := range s.URLs {
			l := strings.ToLower(strings.TrimSpace(u))
			if strings.HasPrefix(l, "turn:") || strings.HasPrefix(l, "turns:") {
				return true
			}
		}
	}
	return false
}

// envICEServers is a variable so tests can replace the env fallback.
var envICEServers = loadEnvICEServers

func loadEnvICEServers() ([]ICEServer, error) {
	raw := strings.TrimSpace(config.WhatsappCallICEServers)
	if raw == "" {
		return nil, nil
	}
	var servers []struct {
		URLs       json.RawMessage `json:"urls"`
		Username   string          `json:"username"`
		Credential string          `json:"credential"`
	}
	if err := json.Unmarshal([]byte(raw), &servers); err != nil {
		return nil, fmt.Errorf("%w: WHATSAPP_CALL_ICE_SERVERS is not a JSON array of RTCIceServer", ErrInvalidICE)
	}
	out := make([]ICEServer, 0, len(servers))
	for _, s := range servers {
		var urls []string
		var one string
		if err := json.Unmarshal(s.URLs, &one); err == nil {
			urls = []string{one}
		} else if err := json.Unmarshal(s.URLs, &urls); err != nil {
			return nil, fmt.Errorf("%w: WHATSAPP_CALL_ICE_SERVERS urls must be a string or an array", ErrInvalidICE)
		}
		out = append(out, ICEServer{URLs: urls, Username: s.Username, Credential: s.Credential})
	}
	return out, nil
}

// peerConfiguration turns options into the pion configuration.
func (o MediaOptions) peerConfiguration() webrtc.Configuration {
	cfg := webrtc.Configuration{}
	for _, s := range o.ICEServers {
		srv := webrtc.ICEServer{URLs: s.URLs}
		if s.Username != "" || s.Credential != "" {
			srv.Username = s.Username
			srv.Credential = s.Credential
			srv.CredentialType = webrtc.ICECredentialTypePassword
		}
		cfg.ICEServers = append(cfg.ICEServers, srv)
	}
	if o.RelayOnly {
		cfg.ICETransportPolicy = webrtc.ICETransportPolicyRelay
	}
	return cfg
}
