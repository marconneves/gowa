package callaudio

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

var (
	ErrDisabled    = errors.New("call audio is disabled (set WHATSAPP_CALL_AUDIO=true and restart)")
	ErrNotAttached = errors.New("this device has no call client; restart GoWA with WHATSAPP_CALL_AUDIO=true so it is attached before connecting")
	ErrNotLoggedIn = errors.New("device is not connected and logged in")
	ErrBusy        = errors.New("device already has an active call")
	ErrNotFound    = errors.New("call not found")
	ErrEnded       = errors.New("call already ended")
	ErrHasBrowser  = errors.New("call already has a browser audio connection")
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

// Session is one outbound call placed through this GoWA process.
type Session struct {
	mu         sync.Mutex
	id         string
	deviceID   string
	to         string
	state      string
	reason     string
	rawReason  string
	startedAt  time.Time
	ringingAt  time.Time
	acceptedAt time.Time
	activeAt   time.Time
	endedAt    time.Time
	localEnd   bool

	call     *meowcaller.Call
	mic      *micSource
	sink     *peerSink
	rec      *stereoRecorder
	recPath  string
	bridge   *browserBridge
	finished chan struct{}
}

// Snapshot is the JSON view of a session.
type Snapshot struct {
	CallID       string         `json:"call_id"`
	DeviceID     string         `json:"device_id"`
	To           string         `json:"to"`
	Direction    string         `json:"direction"`
	State        string         `json:"state"`
	Reason       string         `json:"reason,omitempty"`
	RawReason    string         `json:"raw_reason,omitempty"`
	StartedAt    time.Time      `json:"started_at"`
	RingingAt    *time.Time     `json:"ringing_at,omitempty"`
	AcceptedAt   *time.Time     `json:"accepted_at,omitempty"`
	EndedAt      *time.Time     `json:"ended_at,omitempty"`
	DurationSec  float64        `json:"duration_sec"`
	RingSec      float64        `json:"ring_sec"`
	Recording    bool           `json:"recording_available"`
	BrowserState string         `json:"browser_state,omitempty"`
	Stats        map[string]any `json:"stats"`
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

func deviceKey(wa *whatsmeow.Client) string {
	if wa != nil && wa.Store != nil && wa.Store.ID != nil {
		return wa.Store.ID.ToNonAD().String()
	}
	return ""
}

// Start places an outbound 1:1 voice call from the device to phone. It returns as soon
// as the offer is on the wire; progress arrives through call.state webhooks.
func Start(ctx context.Context, wa *whatsmeow.Client, phone string) (*Snapshot, error) {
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
	dev := deviceKey(wa)

	sessionsMu.Lock()
	if id, busy := activeByDev[dev]; busy {
		sessionsMu.Unlock()
		return nil, fmt.Errorf("%w (%s)", ErrBusy, id)
	}
	activeByDev[dev] = "pending"
	sessionsMu.Unlock()

	s := &Session{deviceID: dev, to: phone, state: StateCalling, startedAt: time.Now(), finished: make(chan struct{})}
	s.mic = newMicSource(nil)
	s.sink = &peerSink{}

	call, err := caller.Call(ctx, phone)
	if err != nil {
		sessionsMu.Lock()
		delete(activeByDev, dev)
		sessionsMu.Unlock()
		return nil, fmt.Errorf("place call: %w", err)
	}
	s.id = call.ID()
	s.call = call

	if err := os.MkdirAll(RecordingsDir(), 0o750); err == nil {
		if path := RecordingPath(s.id); path != "" {
			if rec, err := newStereoRecorder(path); err == nil {
				s.rec, s.recPath = rec, path
				s.mic.onFrame = rec.Left
				s.sink.onFrame = rec.Right
			} else {
				logrus.Errorf("callaudio: cannot create recording %s: %v", path, err)
			}
		}
	}

	sessionsMu.Lock()
	sessions[s.id] = s
	activeByDev[dev] = s.id
	sessionsMu.Unlock()

	call.Play(s.mic)
	call.Receive(s.sink)
	call.OnStateChange(func(p meowcaller.CallPhase) { s.onPhase(p) })
	call.OnPeerAccept(func() { s.transition(StateAccepted, func() { s.acceptedAt = time.Now() }) })
	call.OnEnd(func(reason string) { s.onEnd(reason) })

	logrus.Infof("callaudio: outbound call %s from %s placed", s.id, dev)
	s.emit(StateCalling)
	go s.ringWatchdog()
	return s.Snapshot(), nil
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
	call := s.call
	if unanswered {
		s.reason = "no_answer"
		s.localEnd = true
	}
	s.mu.Unlock()
	if unanswered && call != nil {
		logrus.Infof("callaudio: call %s not answered in %s, hanging up", s.id, RingTimeout)
		_ = call.Hangup()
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
		switch {
		case raw == "rejected":
			s.reason = "rejected"
		case raw == "hangup": // meowcaller reports "hangup" only for our own Hangup()
			s.reason = "local_hangup"
		case len(raw) > 7 && raw[:7] == "server:":
			s.reason = "failed"
		case s.acceptedAt.IsZero():
			s.reason = "remote_cancelled"
		default:
			s.reason = "remote_hangup"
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
			logrus.Errorf("callaudio: finalize recording %s: %v", s.id, err)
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
	logrus.Infof("callaudio: call %s ended reason=%s raw=%q duration=%.1fs", s.id, snap.Reason, raw, snap.DurationSec)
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
		logrus.Warnf("callaudio: hangup %s: %v", callID, err)
	}
	return s.Snapshot(), nil
}

// ConnectBrowser answers a browser WebRTC offer for the call's audio.
func ConnectBrowser(ctx context.Context, callID, offerSDP string) (string, error) {
	s := Get(callID)
	if s == nil {
		return "", ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return "", ErrEnded
	}
	if s.bridge != nil {
		s.mu.Unlock()
		return "", ErrHasBrowser
	}
	s.mu.Unlock()

	gctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	bridge, answer, err := newBrowserBridge(gctx, offerSDP, s.mic)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	if s.state == StateEnded || s.bridge != nil {
		s.mu.Unlock()
		bridge.Close()
		return "", ErrEnded
	}
	s.bridge = bridge
	s.mu.Unlock()
	s.sink.setBrowser(bridge.Send)
	return answer, nil
}

// Get returns a session by call id (sessions live in memory until restart).
func Get(callID string) *Session {
	sessionsMu.Lock()
	defer sessionsMu.Unlock()
	return sessions[callID]
}

// DeviceID returns the storage device id that placed the call.
func (s *Session) DeviceID() string { return s.deviceID }

// Snapshot returns a copy of the session's public state.
func (s *Session) Snapshot() *Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := &Snapshot{
		CallID: s.id, DeviceID: s.deviceID, To: s.to, Direction: "outgoing",
		State: s.state, Reason: s.reason, RawReason: s.rawReason, StartedAt: s.startedAt,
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
		snap.BrowserState, _ = s.bridge.state.Load().(string)
		snap.Stats["browser_rtp_in"] = s.bridge.rxPkts.Load()
		snap.Stats["browser_frames_out"] = s.bridge.txFrames.Load()
	}
	snap.Stats["mic_frames_sent"] = s.mic.sent.Load()
	snap.Stats["mic_frames_silent"] = s.mic.silent.Load()
	snap.Stats["mic_underruns"] = s.mic.underrun.Load()
	snap.Stats["mic_dropped_ms"] = s.mic.dropped.Load() * 1000 / sampleRate
	snap.Stats["mic_buffered_ms"] = s.mic.Buffered() * 1000 / sampleRate
	snap.Stats["peer_frames_in"] = s.sink.frames.Load()
	return snap
}

func round1(v float64) float64 { return float64(int64(v*10+0.5)) / 10 }

func (s *Session) emit(state string) {
	fwd := getForwarder()
	if fwd == nil {
		return
	}
	snap := s.Snapshot()
	payload := map[string]any{
		"call_id":      snap.CallID,
		"to":           snap.To,
		"direction":    snap.Direction,
		"state":        state,
		"started_at":   snap.StartedAt.Format(time.RFC3339),
		"duration_sec": snap.DurationSec,
		"ring_sec":     snap.RingSec,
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
	body := map[string]any{
		"event":     "call.state",
		"timestamp": time.Now().Format(time.RFC3339),
		"device_id": snap.DeviceID,
		"payload":   payload,
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := fwd(ctx, body, "call.state"); err != nil {
			logrus.Errorf("callaudio: forward call.state %s: %v", state, err)
		}
	}()
}
