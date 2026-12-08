package usecase

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/livecall"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/validations"
	"go.mau.fi/whatsmeow"
)

// Live calls: outbound 1:1 voice/video calls whose media is bridged to the operator's
// browser (infrastructure/livecall). Every operation is scoped to the device in ctx.

func liveClient(ctx context.Context) (*whatsmeow.Client, error) {
	client := whatsapp.ClientFromContext(ctx)
	if client == nil {
		return nil, pkgError.ErrWaCLI
	}
	return client, nil
}

func toCallInfo(s *livecall.Snapshot) domainCall.CallInfo {
	return domainCall.CallInfo{
		CallID: s.CallID, DeviceID: s.DeviceID, ChatJID: s.ChatJID, To: s.To, From: s.From, FromLID: s.FromLID, Direction: s.Direction,
		Video: s.Video, State: s.State, Reason: s.Reason, StartedAt: s.StartedAt, AcceptedAt: s.AcceptedAt,
		EndedAt: s.EndedAt, DurationSec: s.DurationSec, RingSec: s.RingSec, Recording: s.Recording,
		Live: s.Live, MediaState: s.MediaState, LocalVideo: s.LocalVideo, PeerVideo: s.PeerVideo, Stats: s.Stats,
	}
}

// liveSession returns the in-memory session when it belongs to the ctx device.
func liveSession(ctx context.Context, callID string) (*livecall.Session, error) {
	client, err := liveClient(ctx)
	if err != nil {
		return nil, err
	}
	s := livecall.Get(strings.TrimSpace(callID))
	if s == nil || s.DeviceID() != livecall.DeviceKey(client) {
		return nil, livecall.ErrNotFound
	}
	return s, nil
}

func (service serviceCall) StartCall(ctx context.Context, request domainCall.StartCallRequest) (domainCall.CallInfo, error) {
	if err := validations.ValidateStartCall(ctx, &request); err != nil {
		return domainCall.CallInfo{}, err
	}
	client, err := liveClient(ctx)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	snap, err := livecall.Start(ctx, client, request.Phone, livecall.StartOptions{Video: request.Video})
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	return toCallInfo(snap), nil
}

func (service serviceCall) GetActiveCall(ctx context.Context) (*domainCall.CallInfo, error) {
	client, err := liveClient(ctx)
	if err != nil {
		return nil, err
	}
	s := livecall.Active(client)
	if s == nil {
		return nil, nil
	}
	info := toCallInfo(s.Snapshot())
	return &info, nil
}

func (service serviceCall) GetCall(ctx context.Context, callID string) (domainCall.CallInfo, error) {
	if s, err := liveSession(ctx, callID); err == nil {
		return toCallInfo(s.Snapshot()), nil
	}
	return service.storedCall(ctx, callID)
}

// storedCall reads an ended call back from chat storage (survives restarts).
func (service serviceCall) storedCall(ctx context.Context, callID string) (domainCall.CallInfo, error) {
	deviceID := deviceIDFromContext(ctx)
	callID = strings.TrimSpace(callID)
	if deviceID == "" || callID == "" || service.chatStorageRepo == nil {
		return domainCall.CallInfo{}, livecall.ErrNotFound
	}
	msg, err := service.chatStorageRepo.GetMessageByIDAndDevice(deviceID, whatsapp.CallMessageID(callID))
	if err != nil || msg == nil || msg.MediaType != "call" {
		return domainCall.CallInfo{}, livecall.ErrNotFound
	}
	var meta domainCall.CallMetadata
	_ = json.Unmarshal([]byte(msg.CallMetadata), &meta)
	info := domainCall.CallInfo{
		CallID: callID, DeviceID: deviceID, ChatJID: msg.ChatJID, Direction: meta.Direction, Video: meta.Video,
		State: meta.State, Reason: meta.Reason, StartedAt: msg.Timestamp, DurationSec: meta.DurationSec,
		RingSec: meta.RingSec, Recording: meta.Recording,
	}
	if info.Direction == "" {
		info.Direction = "incoming"
		if msg.IsFromMe {
			info.Direction = "outgoing"
		}
	}
	parse := func(v string) *time.Time {
		if t, err := time.Parse(time.RFC3339, v); err == nil {
			return &t
		}
		return nil
	}
	info.AcceptedAt, info.EndedAt = parse(meta.AcceptedAt), parse(meta.EndedAt)
	// A record left mid-call by a restart can no longer be live (legacy incoming rows
	// carry no state at all).
	if info.State != "" && info.State != livecall.StateEnded {
		info.State, info.Reason = livecall.StateEnded, "interrupted"
	}
	return info, nil
}

func (service serviceCall) EndCall(ctx context.Context, callID string) (domainCall.CallInfo, error) {
	s, err := liveSession(ctx, callID)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	snap, err := livecall.End(s.Snapshot().CallID)
	if err != nil && !errors.Is(err, livecall.ErrEnded) {
		return domainCall.CallInfo{}, err
	}
	return toCallInfo(snap), nil
}

func (service serviceCall) AnswerCall(ctx context.Context, callID string) (domainCall.CallInfo, error) {
	s, err := liveSession(ctx, callID)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	snap, err := livecall.Answer(s.Snapshot().CallID)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	return toCallInfo(snap), nil
}

func (service serviceCall) RejectLiveCall(ctx context.Context, callID string) (domainCall.CallInfo, error) {
	s, err := liveSession(ctx, callID)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	snap, err := livecall.Reject(s.Snapshot().CallID)
	if err != nil && !errors.Is(err, livecall.ErrEnded) {
		return domainCall.CallInfo{}, err
	}
	return toCallInfo(snap), nil
}

func (service serviceCall) SetCallVideo(ctx context.Context, callID string, request domainCall.SetCallVideoRequest) (domainCall.CallInfo, error) {
	s, err := liveSession(ctx, callID)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	snap, err := livecall.SetVideo(s.Snapshot().CallID, request.Enabled)
	if err != nil {
		return domainCall.CallInfo{}, err
	}
	return toCallInfo(snap), nil
}

func (service serviceCall) ConnectCallMedia(ctx context.Context, callID string, request domainCall.CallMediaRequest) (domainCall.CallMediaResponse, error) {
	if strings.TrimSpace(request.SDP) == "" {
		return domainCall.CallMediaResponse{}, pkgError.ValidationError("sdp: cannot be blank.")
	}
	s, err := liveSession(ctx, callID)
	if err != nil {
		return domainCall.CallMediaResponse{}, err
	}
	servers := make([]livecall.ICEServer, 0, len(request.ICEServers))
	for _, srv := range request.ICEServers {
		servers = append(servers, livecall.ICEServer{URLs: srv.URLs, Username: srv.Username, Credential: srv.Credential})
	}
	opts, err := livecall.NewMediaOptions(servers, request.ICETransportPolicy)
	if err != nil {
		return domainCall.CallMediaResponse{}, err // ErrInvalidICE: 400 ICE_CONFIG_INVALID
	}
	answer, err := livecall.ConnectBrowser(ctx, s.Snapshot().CallID, request.SDP, opts)
	if err != nil {
		return domainCall.CallMediaResponse{}, err
	}
	return domainCall.CallMediaResponse{Type: "answer", SDP: answer}, nil
}

func (service serviceCall) GetCallRecording(ctx context.Context, callID string) (domainCall.CallRecording, error) {
	info, err := service.GetCall(ctx, callID)
	if err != nil {
		return domainCall.CallRecording{}, err
	}
	if info.Live {
		return domainCall.CallRecording{}, fmt.Errorf("%w: the recording is available after the call ends", livecall.ErrEnded)
	}
	path := livecall.RecordingPath(info.CallID)
	if path == "" {
		return domainCall.CallRecording{}, livecall.ErrNotFound
	}
	if _, err := os.Stat(path); err != nil {
		return domainCall.CallRecording{}, livecall.ErrNotFound
	}
	return domainCall.CallRecording{Path: path, Filename: info.CallID + ".wav"}, nil
}
