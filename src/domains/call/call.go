package call

import (
	"context"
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
type CallMediaRequest struct {
	SDP string `json:"sdp" form:"sdp"`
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
