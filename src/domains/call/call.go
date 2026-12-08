package call

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

type ICallUsecase interface {
	RejectCall(ctx context.Context, callerJID string, callID string) error
	ListCallLogs(ctx context.Context, request ListCallLogsRequest) (ListCallLogsResponse, error)

	// Live calls (WHATSAPP_CALL_AUDIO). Media flows through the browser over WebRTC.
	StartCall(ctx context.Context, request StartCallRequest) (CallInfo, error)
	GetActiveCall(ctx context.Context) (*CallInfo, error)
	GetCall(ctx context.Context, callID string) (CallInfo, error)
	EndCall(ctx context.Context, callID string) (CallInfo, error)
	// AnswerCall picks up a ringing incoming call; RejectLiveCall declines it.
	AnswerCall(ctx context.Context, callID string) (CallInfo, error)
	RejectLiveCall(ctx context.Context, callID string) (CallInfo, error)
	SetCallVideo(ctx context.Context, callID string, request SetCallVideoRequest) (CallInfo, error)
	ConnectCallMedia(ctx context.Context, callID string, request CallMediaRequest) (CallMediaResponse, error)
	GetCallRecording(ctx context.Context, callID string) (CallRecording, error)
}

// StartCallRequest places an outbound call. Phone accepts a number (with country code)
// or a JID.
type StartCallRequest struct {
	Phone string `json:"phone" form:"phone"`
	Video bool   `json:"video" form:"video"`
}

type SetCallVideoRequest struct {
	Enabled bool `json:"enabled" form:"enabled"`
}

// CallMediaRequest carries the browser's WebRTC SDP offer (non-trickle: gather ICE first).
//
// ICEServers/ICETransportPolicy configure GoWA's own side of the connection, e.g. a
// TURN relay when neither GoWA nor the browser can receive inbound connections. The
// credentials are short-lived and must never be logged, stored or returned.
type CallMediaRequest struct {
	SDP                string      `json:"sdp" form:"sdp"`
	ICEServers         []ICEServer `json:"ice_servers,omitempty"`
	ICETransportPolicy string      `json:"ice_transport_policy,omitempty"` // "all" (default) or "relay"
}

// String never prints the SDP or ICE credentials.
func (r CallMediaRequest) String() string {
	return fmt.Sprintf("CallMediaRequest{sdp: %d bytes, ice_servers: %v, ice_transport_policy: %q}",
		len(r.SDP), r.ICEServers, r.ICETransportPolicy)
}

// GoString keeps %#v from printing credentials.
func (r CallMediaRequest) GoString() string { return r.String() }

// ICEServer is a WebRTC RTCIceServer: urls may be a string or an array of
// stun:/turn:/turns: URLs.
type ICEServer struct {
	URLs       ICEURLs `json:"urls"`
	Username   string  `json:"username,omitempty"`
	Credential string  `json:"credential,omitempty"`
}

// String redacts the credential (and the username, which TURN REST APIs often derive
// from the credential's expiry and identity).
func (s ICEServer) String() string {
	cred := ""
	if s.Username != "" || s.Credential != "" {
		cred = " credential=[redacted]"
	}
	return fmt.Sprintf("{urls=%v%s}", []string(s.URLs), cred)
}

// GoString keeps %#v from printing credentials.
func (s ICEServer) GoString() string { return s.String() }

// ICEURLs accepts a single URL string or an array of URL strings.
type ICEURLs []string

func (u *ICEURLs) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*u = ICEURLs{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return errors.New("urls must be a string or an array of strings")
	}
	*u = many
	return nil
}

type CallMediaResponse struct {
	Type string `json:"type"`
	SDP  string `json:"sdp"`
}

// CallInfo is a live call or a stored call record.
type CallInfo struct {
	CallID      string         `json:"call_id"`
	DeviceID    string         `json:"device_id"`
	ChatJID     string         `json:"chat_jid"`
	To          string         `json:"to,omitempty"`
	From        string         `json:"from,omitempty"`
	FromLID     string         `json:"from_lid,omitempty"`
	Direction   string         `json:"direction"`
	Video       bool           `json:"video"`
	State       string         `json:"state"`
	Reason      string         `json:"reason,omitempty"`
	StartedAt   time.Time      `json:"started_at"`
	AcceptedAt  *time.Time     `json:"accepted_at,omitempty"`
	EndedAt     *time.Time     `json:"ended_at,omitempty"`
	DurationSec float64        `json:"duration_sec"`
	RingSec     float64        `json:"ring_sec"`
	Recording   bool           `json:"recording_available"`
	Live        bool           `json:"live"`
	MediaState  string         `json:"media_state,omitempty"`
	LocalVideo  bool           `json:"local_video"`
	PeerVideo   bool           `json:"peer_video"`
	Stats       map[string]any `json:"stats,omitempty"`
}

// CallRecording locates a call's recording: a 16 kHz 16-bit stereo WAV
// (left = this device's operator, right = the other party).
type CallRecording struct {
	Path     string
	Filename string
}

type RejectCallRequest struct {
	CallerJID string `json:"caller_jid" form:"caller_jid"`
	CallID    string `json:"call_id" form:"call_id"`
}

type ListCallLogsRequest struct {
	Limit   int    `json:"limit" query:"limit"`
	Offset  int    `json:"offset" query:"offset"`
	ChatJID string `json:"chat_jid" query:"chat_jid"`
}

type ListCallLogsResponse struct {
	Data       []CallLogInfo      `json:"data"`
	Pagination PaginationResponse `json:"pagination"`
}

type CallLogInfo struct {
	ID           string       `json:"id"`
	ChatJID      string       `json:"chat_jid"`
	SenderJID    string       `json:"sender_jid"`
	Timestamp    string       `json:"timestamp"`
	IsFromMe     bool         `json:"is_from_me"`
	CallMetadata CallMetadata `json:"call_metadata"`
}

// CallMetadata mirrors the JSON stored on the synthetic call message row.
// Rows written before outgoing calls existed carry only the incoming fields.
type CallMetadata struct {
	CallID         string `json:"call_id"`
	AutoRejected   bool   `json:"auto_rejected"`
	RemotePlatform string `json:"remote_platform,omitempty"`
	RemoteVersion  string `json:"remote_version,omitempty"`
	GroupJID       string `json:"group_jid,omitempty"`

	Direction   string  `json:"direction,omitempty"` // "incoming" | "outgoing"
	Video       bool    `json:"video,omitempty"`
	State       string  `json:"state,omitempty"`
	Reason      string  `json:"reason,omitempty"`
	AcceptedAt  string  `json:"accepted_at,omitempty"`
	EndedAt     string  `json:"ended_at,omitempty"`
	DurationSec float64 `json:"duration_sec,omitempty"`
	RingSec     float64 `json:"ring_sec,omitempty"`
	Recording   bool    `json:"recording_available,omitempty"`
}

type PaginationResponse struct {
	Limit  int `json:"limit"`
	Offset int `json:"offset"`
	Total  int `json:"total"`
}
