package livecall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/purpshell/meowcaller"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
)

// RingTimeout ends an outbound call nobody answered. meowcaller has no timeout of its
// own; WhatsApp clients ring for about 60 s (a live test was answered after 44.5 s).
var RingTimeout = 60 * time.Second

// endedRetention keeps ended sessions in memory for GET /call/:id; older ones are read
// back from chat storage.
const endedRetention = time.Hour

var (
	ErrDisabled    = errors.New("calls are disabled (set WHATSAPP_CALL_AUDIO=true and restart)")
	ErrNotAttached = errors.New("this device has no call client; restart GoWA with WHATSAPP_CALL_AUDIO=true so it is attached before connecting")
	ErrNotLoggedIn = errors.New("device is not connected and logged in")
	ErrBusy        = errors.New("device already has an active call")
	ErrNotFound    = errors.New("call not found")
	ErrEnded       = errors.New("call already ended")
	ErrState       = errors.New("not allowed in the call's current state")
)

// Call states published in call.state webhooks and GET /call/:id.
const (
	StateCalling  = "calling"
	StateRinging  = "ringing"
	StateAccepted = "accepted"
	StateActive   = "active" // media flowing with WhatsApp
	StateRejected = "rejected"
	StateEnded    = "ended"
)

// StartOptions controls an outbound call.
type StartOptions struct {
	// Video places a WhatsApp video call. The browser must then offer a camera track.
	Video bool
}

// RecordStore persists a call's current state (chat history / call logs). It is
// injected by the whatsapp package, which owns chat storage.
type RecordStore func(ctx context.Context, wa *whatsmeow.Client, snap *Snapshot)

var recordStore RecordStore

// SetRecordStore registers the call-record persistence hook.
func SetRecordStore(fn RecordStore) {
	registryMu.Lock()
	recordStore = fn
	registryMu.Unlock()
}

func getRecordStore() RecordStore {
	registryMu.Lock()
	defer registryMu.Unlock()
	return recordStore
}

// Session is one outbound call placed through this GoWA process.
type Session struct {
	mu         sync.Mutex
	id         string
	deviceID   string
	direction  string // "outgoing" | "incoming"
	to         string // outgoing: dialled number (digits)
	from       string // incoming: caller number (digits), when the LID maps to one
	fromLID    string // incoming: caller LID
	chatJID    string
	video      bool
	state      string
	reason     string
	rawReason  string
	startedAt  time.Time
	ringingAt  time.Time
	acceptedAt time.Time
	activeAt   time.Time
	endedAt    time.Time
	localEnd   bool
	localVideo bool
	peerVideo  bool

	wa       *whatsmeow.Client
	call     *meowcaller.Call
	mic      *micSource
	sink     *peerSink
	rec      *stereoRecorder
	recPath  string
	bridge   *browserBridge
	finished chan struct{}
	emitMu   sync.Mutex // keeps state records and webhooks in order
}

// Snapshot is the JSON view of a session.
type Snapshot struct {
	CallID      string         `json:"call_id"`
	DeviceID    string         `json:"device_id"`
	To          string         `json:"to,omitempty"`
	From        string         `json:"from,omitempty"`
	FromLID     string         `json:"from_lid,omitempty"`
	ChatJID     string         `json:"chat_jid"`
	Direction   string         `json:"direction"`
	Video       bool           `json:"video"`
	State       string         `json:"state"`
	Reason      string         `json:"reason,omitempty"`
	RawReason   string         `json:"raw_reason,omitempty"`
	StartedAt   time.Time      `json:"started_at"`
	RingingAt   *time.Time     `json:"ringing_at,omitempty"`
	AcceptedAt  *time.Time     `json:"accepted_at,omitempty"`
	EndedAt     *time.Time     `json:"ended_at,omitempty"`
	DurationSec float64        `json:"duration_sec"`
	RingSec     float64        `json:"ring_sec"`
	Recording   bool           `json:"recording_available"`
	MediaState  string         `json:"media_state,omitempty"` // browser WebRTC connection state
	LocalVideo  bool           `json:"local_video"`
	PeerVideo   bool           `json:"peer_video"`
	Live        bool           `json:"live"`
	Stats       map[string]any `json:"stats,omitempty"`
}

var (
	sessionsMu  sync.Mutex
	sessions    = map[string]*Session{}
	activeByDev = map[string]string{}
	safeCallID  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

// RecordingsDir is where call recordings are written.
func RecordingsDir() string { return filepath.Join(config.PathStorages, "calls") }

// RecordingPath returns the stereo WAV path for a call id, or "" if the id is unsafe.
func RecordingPath(callID string) string {
	if !safeCallID.MatchString(callID) {
		return ""
	}
	return filepath.Join(RecordingsDir(), callID+".wav")
}

// DeviceKey is the storage device id (client.Store.ID.ToNonAD()).
func DeviceKey(wa *whatsmeow.Client) string {
	if wa != nil && wa.Store != nil && wa.Store.ID != nil {
		return wa.Store.ID.ToNonAD().String()
	}
	return ""
}

// digitsOnly keeps the digits of a phone number or the user part of a JID.
func digitsOnly(target string) string {
	if i := strings.IndexAny(target, "@:"); i >= 0 {
		target = target[:i]
	}
	return strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, target)
}

// ChatJIDFor turns a phone number or JID into the chat JID used for storage.
func ChatJIDFor(target string) string {
	target = strings.TrimSpace(target)
	if strings.Contains(target, "@") {
		return strings.Replace(target, "@c.us", "@s.whatsapp.net", 1)
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, target)
	return digits + "@s.whatsapp.net"
}

// Start places an outbound 1:1 call from the device. It returns as soon as the offer is
// on the wire; progress arrives through call.state webhooks and GET /call/:id.
func Start(ctx context.Context, wa *whatsmeow.Client, target string, opts StartOptions) (*Snapshot, error) {
	if !config.WhatsappCallAudio {
		return nil, ErrDisabled
	}
	caller, ok := callerFor(wa)
	if !ok {
		return nil, ErrNotAttached
	}
	if !wa.IsConnected() || !wa.IsLoggedIn() {
		return nil, ErrNotLoggedIn
	}
	dev := DeviceKey(wa)

	sessionsMu.Lock()
	pruneLocked()
	if id, busy := activeByDev[dev]; busy {
		sessionsMu.Unlock()
		return nil, fmt.Errorf("%w (%s)", ErrBusy, id)
	}
	activeByDev[dev] = "pending"
	sessionsMu.Unlock()

	s := &Session{
		deviceID: dev, direction: "outgoing", to: digitsOnly(target), chatJID: ChatJIDFor(target), video: opts.Video, localVideo: opts.Video,
		state: StateCalling, startedAt: time.Now(), finished: make(chan struct{}), wa: wa,
	}
	s.mic = newMicSource(nil)
	s.sink = &peerSink{}

	call, err := caller.CallWithOptions(ctx, target, meowcaller.CallOptions{Video: opts.Video})
	if err != nil {
		sessionsMu.Lock()
		delete(activeByDev, dev)
		sessionsMu.Unlock()
		return nil, fmt.Errorf("place call: %w", err)
	}
	s.id = call.ID()
	s.call = call

	s.startRecording()

	sessionsMu.Lock()
	sessions[s.id] = s
	activeByDev[dev] = s.id
	sessionsMu.Unlock()

	s.wire()

	logrus.Infof("livecall: outbound %s call %s from %s placed", kind(opts.Video), s.id, dev)
	s.emit(StateCalling)
	go s.ringWatchdog()
	return s.Snapshot(), nil
}

// wire attaches the session's media and listeners to its meowcaller call.
func (s *Session) wire() {
	call := s.call
	call.Play(s.mic)
	call.Receive(s.sink)
	call.OnStateChange(func(p meowcaller.CallPhase) { s.onPhase(p) })
	call.OnPeerAccept(func() { s.transition(StateAccepted, func() { s.acceptedAt = time.Now() }) })
	call.OnEnd(func(reason string) { s.onEnd(reason) })
	call.OnVideoKeyframeRequest(func() { s.withBridge(func(b *browserBridge) { b.RequestKeyframe() }) })
	call.OnVideoState(func(vs meowcaller.VideoState) { s.onPeerVideo(vs) })
}

// startRecording opens the call's stereo WAV (left = operator, right = contact).
func (s *Session) startRecording() {
	if err := os.MkdirAll(RecordingsDir(), 0o750); err != nil {
		return
	}
	path := RecordingPath(s.id)
	if path == "" {
		return
	}
	rec, err := newStereoRecorder(path)
	if err != nil {
		logrus.Errorf("livecall: cannot create recording %s: %v", path, err)
		return
	}
	s.rec, s.recPath = rec, path
	s.mic.onFrame = rec.Left
	s.sink.onFrame = rec.Right
}

func kind(video bool) string {
	if video {
		return "video"
	}
	return "voice"
}

func (s *Session) withBridge(fn func(*browserBridge)) {
	s.mu.Lock()
	b := s.bridge
	s.mu.Unlock()
	if b != nil {
		fn(b)
	}
}

func (s *Session) onPeerVideo(vs meowcaller.VideoState) {
	s.mu.Lock()
	s.peerVideo = vs.Active || vs.Upgrade
	b := s.bridge
	call := s.call
	s.mu.Unlock()
	// The peer asked to turn a voice call into video: accept when the browser can show it.
	if vs.Upgrade && b.HasVideo() && call != nil {
		if err := call.AcceptVideo(); err != nil {
			logrus.Warnf("livecall: accept peer video %s: %v", s.id, err)
		}
	}
}

func (s *Session) onPhase(p meowcaller.CallPhase) {
	switch p {
	case meowcaller.CallPhaseRinging:
		s.markRinging()
	case meowcaller.CallPhaseActive:
		s.transition(StateActive, func() {
			s.activeAt = time.Now()
			if s.acceptedAt.IsZero() {
				s.acceptedAt = s.activeAt
			}
		})
		// WhatsApp drops video until an IDR; the browser's first one was likely sent
		// before the callee answered.
		s.withBridge(func(b *browserBridge) { b.RequestKeyframe() })
	}
}

// markRinging records the callee's device ringing (preaccept). It only applies while
// the call is still calling, so a late preaccept cannot move an answered call back.
func (s *Session) markRinging() {
	s.mu.Lock()
	if s.state != StateCalling {
		s.mu.Unlock()
		return
	}
	s.state = StateRinging
	s.ringingAt = time.Now()
	s.mu.Unlock()
	s.emit(StateRinging)
}

// transition moves to state once (states never repeat) and emits a webhook.
func (s *Session) transition(state string, mutate func()) {
	s.mu.Lock()
	if s.state == StateEnded || s.state == state || (state == StateAccepted && s.state == StateActive) {
		s.mu.Unlock()
		return
	}
	s.state = state
	if mutate != nil {
		mutate()
	}
	s.mu.Unlock()
	s.emit(state)
}

func (s *Session) ringWatchdog() {
	select {
	case <-s.finished:
		return
	case <-time.After(RingTimeout):
	}
	s.mu.Lock()
	unanswered := s.state != StateEnded && s.acceptedAt.IsZero()
	call, incoming := s.call, s.direction == "incoming"
	if unanswered {
		s.reason = "no_answer"
		if incoming {
			s.reason = "missed"
		}
		s.localEnd = true
	}
	s.mu.Unlock()
	switch {
	case !unanswered:
	case incoming:
		// Never decline on the operator's behalf: the phone keeps ringing on the
		// account's other devices. Just close our side as missed.
		logrus.Infof("livecall: incoming call %s not answered in %s, marking missed", s.id, RingTimeout)
		s.onEnd("ring_timeout")
	case call != nil:
		logrus.Infof("livecall: call %s not answered in %s, hanging up", s.id, RingTimeout)
		_ = call.Hangup()
	}
}

func endReason(raw string, answered bool) string {
	switch {
	case strings.Contains(raw, "elsewhere"):
		return "answered_elsewhere"
	case raw == "rejected":
		return "rejected"
	case raw == "hangup": // meowcaller reports "hangup" only for our own Hangup()
		return "local_hangup"
	case strings.HasPrefix(raw, "server:"), raw == "offer_failed":
		return "failed"
	case !answered:
		return "remote_cancelled"
	default:
		return "remote_hangup"
	}
}

func (s *Session) onEnd(raw string) {
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return
	}
	s.endedAt = time.Now()
	s.rawReason = raw
	if s.reason == "" {
		s.reason = endReason(raw, !s.acceptedAt.IsZero())
		if s.direction == "incoming" {
			s.reason = incomingEndReason(raw, s.reason, !s.acceptedAt.IsZero(), s.localEnd)
		}
	}
	rejected := s.reason == "rejected"
	s.state = StateEnded
	bridge, rec := s.bridge, s.rec
	s.mu.Unlock()

	close(s.finished)
	_ = s.mic.Close()
	if bridge != nil {
		bridge.Close()
	}
	if rec != nil {
		if err := rec.Close(); err != nil {
			logrus.Errorf("livecall: finalize recording %s: %v", s.id, err)
		}
	}
	sessionsMu.Lock()
	if activeByDev[s.deviceID] == s.id {
		delete(activeByDev, s.deviceID)
	}
	sessionsMu.Unlock()

	if rejected {
		s.emit(StateRejected)
	}
	snap := s.Snapshot()
	logrus.Infof("livecall: call %s ended reason=%s raw=%q duration=%.1fs", s.id, snap.Reason, raw, snap.DurationSec)
	s.emit(StateEnded)
}

// End hangs up a live call.
func End(callID string) (*Snapshot, error) {
	s := Get(callID)
	if s == nil {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return s.Snapshot(), ErrEnded
	}
	s.localEnd = true
	call := s.call
	s.mu.Unlock()
	if err := call.Hangup(); err != nil {
		logrus.Warnf("livecall: hangup %s: %v", callID, err)
	}
	return s.Snapshot(), nil
}

// SetVideo turns the operator's camera on or off. On a voice call, turning it on asks
// the peer to upgrade to video.
func SetVideo(callID string, enabled bool) (*Snapshot, error) {
	s := Get(callID)
	if s == nil {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return s.Snapshot(), ErrEnded
	}
	call, wasVideo := s.call, s.video
	s.mu.Unlock()

	var err error
	switch {
	case enabled && !wasVideo:
		err = call.StartVideo()
	default:
		err = call.SetVideoEnabled(enabled)
	}
	if err != nil {
		return s.Snapshot(), fmt.Errorf("set video: %w", err)
	}
	s.mu.Lock()
	s.localVideo = enabled
	if enabled {
		s.video = true
	}
	s.mu.Unlock()
	if enabled {
		s.withBridge(func(b *browserBridge) { b.RequestKeyframe() })
	}
	return s.Snapshot(), nil
}

// ConnectBrowser answers a browser WebRTC offer carrying the operator's microphone and,
// for video, camera. A later offer replaces the current browser connection.
func ConnectBrowser(ctx context.Context, callID, offerSDP string, opts MediaOptions) (string, error) {
	s := Get(callID)
	if s == nil {
		return "", ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return "", ErrEnded
	}
	call := s.call
	s.mu.Unlock()

	gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if len(opts.ICEServers) > 0 {
		logrus.Infof("livecall: call %s media with %s", s.id, opts) // redacted
	}
	bridge, answer, err := newBrowserBridge(gctx, offerSDP, bridgeHooks{
		mic: s.mic,
		onVideo: func(au []byte, dur time.Duration) {
			// Errors mean video media is not up yet (not answered / not upgraded).
			_ = call.SendVideoWithDuration(au, dur)
		},
	}, opts)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		bridge.Close()
		return "", ErrEnded
	}
	// A new offer replaces the previous browser connection (page reload, another tab):
	// one operator holds the call's media at a time.
	previous := s.bridge
	s.bridge = bridge
	s.mu.Unlock()
	if previous != nil {
		logrus.Infof("livecall: call %s media moved to a new browser connection", s.id)
		previous.Close()
	}
	s.sink.setBrowser(bridge.Send)
	if bridge.HasVideo() {
		call.ReceiveVideo(meowcaller.VideoSinkFunc(bridge.SendVideo))
	}
	return answer, nil
}

// Get returns a live or recently ended session by call id.
func Get(callID string) *Session {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	return sessions[callID]
}

// Active returns the device's call in progress, if any.
func Active(wa *whatsmeow.Client) *Session {
	dev := DeviceKey(wa)
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	if id, ok := activeByDev[dev]; ok {
		return sessions[id]
	}
	return nil
}

func pruneLocked() {
	cutoff := time.Now().Add(-endedRetention)
	for id, s := range sessions {
		s.mu.Lock()
		old := s.state == StateEnded && s.endedAt.Before(cutoff)
		s.mu.Unlock()
		if old {
			delete(sessions, id)
		}
	}
}

// DeviceID returns the storage device id that placed the call.
func (s *Session) DeviceID() string { return s.deviceID }

// Snapshot returns a copy of the session's public state.
func (s *Session) Snapshot() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := &Snapshot{
		CallID: s.id, DeviceID: s.deviceID, To: s.to, From: s.from, FromLID: s.fromLID, ChatJID: s.chatJID, Direction: s.direction,
		Video: s.video, State: s.state, Reason: s.reason, RawReason: s.rawReason, StartedAt: s.startedAt,
		LocalVideo: s.localVideo, PeerVideo: s.peerVideo, Live: s.state != StateEnded,
		Stats: map[string]any{},
	}
	tp := func(t time.Time) *time.Time {
		if t.IsZero() {
			return nil
		}
		return &t
	}
	snap.RingingAt, snap.AcceptedAt, snap.EndedAt = tp(s.ringingAt), tp(s.acceptedAt), tp(s.endedAt)
	end := s.endedAt
	if end.IsZero() {
		end = time.Now()
	}
	if !s.acceptedAt.IsZero() {
		snap.DurationSec = round1(end.Sub(s.acceptedAt).Seconds())
		snap.RingSec = round1(s.acceptedAt.Sub(s.startedAt).Seconds())
	} else {
		snap.RingSec = round1(end.Sub(s.startedAt).Seconds())
	}
	snap.Recording = s.recPath != "" && s.state == StateEnded
	if s.bridge != nil {
		snap.MediaState, _ = s.bridge.state.Load().(string)
		snap.Stats["browser_rtp_in"] = s.bridge.rxPkts.Load()
		snap.Stats["browser_frames_out"] = s.bridge.txFrames.Load()
		if local, remote := s.bridge.selectedCandidates(); local != "" {
			// "relay" here means media goes through the TURN server (no inbound port).
			snap.Stats["media_candidate_local"] = local
			snap.Stats["media_candidate_remote"] = remote
		}
		if s.bridge.HasVideo() {
			snap.Stats["video_units_to_whatsapp"] = s.bridge.rxVideoUnits.Load()
			snap.Stats["video_units_to_browser"] = s.bridge.txVideoUnits.Load()
		}
	}
	if s.mic != nil {
		snap.Stats["mic_frames_sent"] = s.mic.sent.Load()
		snap.Stats["mic_frames_silent"] = s.mic.silent.Load()
		snap.Stats["mic_underruns"] = s.mic.underrun.Load()
		snap.Stats["mic_dropped_ms"] = s.mic.dropped.Load() * 1000 / sampleRate
		snap.Stats["mic_buffered_ms"] = s.mic.Buffered() * 1000 / sampleRate
	}
	if s.sink != nil {
		snap.Stats["peer_frames_in"] = s.sink.frames.Load()
	}
	return snap
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

// emit persists the call record and forwards a call.state webhook, in order.
func (s *Session) emit(state string) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()
	snap := s.Snapshot()
	if store := getRecordStore(); store != nil && s.wa != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		store(ctx, s.wa, snap)
		cancel()
	}
	fwd := getForwarder()
	if fwd == nil {
		return
	}
	body := WebhookBody(snap, state)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := fwd(ctx, body, "call.state"); err != nil {
			logrus.Errorf("livecall: forward call.state %s: %v", state, err)
		}
	}()
}

// WebhookBody builds the call.state webhook envelope.
func WebhookBody(snap *Snapshot, state string) map[string]any {
	payload := map[string]any{
		"call_id":      snap.CallID,
		"chat_jid":     snap.ChatJID,
		"direction":    snap.Direction,
		"video":        snap.Video,
		"state":        state,
		"started_at":   snap.StartedAt.Format(time.RFC3339),
		"duration_sec": snap.DurationSec,
		"ring_sec":     snap.RingSec,
	}
	if snap.Direction == "incoming" {
		payload["from"] = snap.From
		if snap.FromLID != "" {
			payload["from_lid"] = snap.FromLID
		}
	} else {
		payload["to"] = snap.To
	}
	if snap.AcceptedAt != nil {
		payload["accepted_at"] = snap.AcceptedAt.Format(time.RFC3339)
	}
	if state == StateEnded || state == StateRejected {
		payload["reason"] = snap.Reason
		payload["raw_reason"] = snap.RawReason
		if snap.EndedAt != nil {
			payload["ended_at"] = snap.EndedAt.Format(time.RFC3339)
		}
		payload["recording_available"] = snap.Recording
	}
	return map[string]any{
		"event":     "call.state",
		"timestamp": time.Now().Format(time.RFC3339),
		"device_id": snap.DeviceID,
		"payload":   payload,
	}
}
