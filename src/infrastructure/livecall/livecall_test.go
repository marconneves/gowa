package livecall

import (
	"errors"

	"go.mau.fi/whatsmeow/types"
	"strings"

	"bytes"
	"context"
	"encoding/binary"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"math"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gotranspile/g722"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
)

func tone(n int, freq float64, phase *float64) []float32 {
	out := make([]float32, n)
	for i := range out {
		out[i] = float32(0.5 * math.Sin(*phase))
		*phase += 2 * math.Pi * freq / sampleRate
	}
	return out
}

func rms(x []float32) float64 {
	var s float64
	for _, v := range x {
		s += float64(v) * float64(v)
	}
	return math.Sqrt(s / float64(len(x)))
}

func TestMicSourcePrefillUnderrunAndCap(t *testing.T) {
	m := newMicSource(nil)
	if f, _ := m.ReadFrame(); rms(f) != 0 || m.silent.Load() != 1 {
		t.Fatalf("expected silence before prefill")
	}
	var ph float64
	m.Push(tone(frameSamples, 440, &ph)) // 60 ms < 80 ms prefill
	if f, _ := m.ReadFrame(); rms(f) != 0 {
		t.Fatalf("expected silence until prefill reached")
	}
	m.Push(tone(frameSamples, 440, &ph)) // 120 ms buffered
	if f, _ := m.ReadFrame(); rms(f) < 0.3 {
		t.Fatalf("expected tone after prefill, rms=%f", rms(f))
	}
	_, _ = m.ReadFrame() // drains the remaining 60 ms
	if f, _ := m.ReadFrame(); rms(f) != 0 || m.underrun.Load() != 1 {
		t.Fatalf("expected underrun silence, underruns=%d", m.underrun.Load())
	}
	m.Push(make([]float32, sampleRate)) // 1 s burst is trimmed
	if got := m.Buffered(); got != micTrimTo {
		t.Fatalf("buffer not trimmed: %d", got)
	}
}

func TestStereoRecorderPairsSkewAndHeader(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.wav")
	r, err := newStereoRecorder(path)
	if err != nil {
		t.Fatal(err)
	}
	one := make([]float32, frameSamples)
	for i := range one {
		one[i] = 0.5
	}
	// Peer silent (muted/unanswered audio): left must still be written after maxSkew.
	for i := 0; i < maxSkewFrames+3; i++ {
		r.Left(one)
	}
	r.Right(one)
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if string(data[0:4]) != "RIFF" || binary.LittleEndian.Uint16(data[22:24]) != 2 {
		t.Fatalf("bad header")
	}
	frames := maxSkewFrames + 3
	if got := binary.LittleEndian.Uint32(data[40:44]); got != uint32(frames*frameSamples*4) {
		t.Fatalf("data len %d", got)
	}
	// First sample pair: left 0.5, right 0 (right frame was paired later).
	l := int16(binary.LittleEndian.Uint16(data[44:46]))
	if l < 16000 {
		t.Fatalf("left channel missing: %d", l)
	}

	var mono bytes.Buffer
	if err := WriteMonoMix(&mono, path); err != nil {
		t.Fatal(err)
	}
	mb := mono.Bytes()
	if binary.LittleEndian.Uint16(mb[22:24]) != 1 || binary.LittleEndian.Uint32(mb[40:44]) != uint32(frames*frameSamples*2) {
		t.Fatalf("bad mono header")
	}
}

// TestBrowserBridgeLoopback plays the browser with a second pion peer: its G.722 tone
// must reach the mic source, and peer frames sent through the bridge must reach it.
func TestBrowserBridgeLoopback(t *testing.T) {
	api, err := newWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	browser, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	micTrack, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1}, "mic", "browser")
	if _, err := browser.AddTrack(micTrack); err != nil {
		t.Fatal(err)
	}
	var heard atomic.Uint64
	browser.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		dec := g722.NewDecoder(g722.Rate64000, 0)
		pcm := make([]int16, 4096)
		for {
			pkt, _, err := tr.ReadRTP()
			if err != nil {
				return
			}
			n := dec.Decode(pcm, pkt.Payload)
			var loud int
			for _, v := range pcm[:n] {
				if v > 8000 || v < -8000 {
					loud++
				}
			}
			if loud > 0 {
				heard.Add(1)
			}
		}
	})
	connected := make(chan struct{})
	browser.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateConnected {
			close(connected)
		}
	})
	offer, _ := browser.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(browser)
	_ = browser.SetLocalDescription(offer)
	<-gathered

	mic := newMicSource(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bridge, answer, err := newBrowserBridge(ctx, browser.LocalDescription().SDP, bridgeHooks{mic: mic}, MediaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	if err := browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-connected:
	case <-time.After(15 * time.Second):
		t.Fatal("browser peer never connected")
	}
	enc := g722.NewEncoder(g722.Rate64000, 0)
	var ph, ph2 float64
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && (mic.pushed.Load() < sampleRate/2 || heard.Load() < 10) {
		// browser -> server: 20 ms of 440 Hz
		pcmF := tone(320, 440, &ph)
		pcm := make([]int16, len(pcmF))
		for i, v := range pcmF {
			pcm[i] = floatToS16(v)
		}
		out := make([]byte, 160)
		n := enc.Encode(out, pcm)
		_ = micTrack.WriteSample(media.Sample{Data: out[:n], Duration: 20 * time.Millisecond})
		// server -> browser: 60 ms frame every third tick
		bridge.Send(tone(frameSamples/3, 880, &ph2))
		time.Sleep(20 * time.Millisecond)
	}
	if mic.pushed.Load() < sampleRate/2 {
		t.Fatalf("browser audio did not reach mic source: %d samples", mic.pushed.Load())
	}
	f1, _ := mic.ReadFrame()
	f2, _ := mic.ReadFrame()
	if rms(f1)+rms(f2) < 0.2 {
		t.Fatalf("decoded browser tone too quiet: %f %f", rms(f1), rms(f2))
	}
	if heard.Load() < 10 {
		t.Fatalf("peer audio did not reach the browser: %d packets", heard.Load())
	}
}

// TestAnnouncedICEIPs checks that WHATSAPP_CALL_AUDIO_ICE_IPS replaces the host
// candidates in the SDP answer (needed when the browser reaches GoWA through an
// address that is not a local interface).
func TestAnnouncedICEIPs(t *testing.T) {
	prev := config.WhatsappCallAudioICEIPs
	config.WhatsappCallAudioICEIPs = []string{"10.1.0.1"}
	defer func() { config.WhatsappCallAudioICEIPs = prev }()

	api, _ := webrtc.NewAPI(), error(nil)
	browser, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	if _, err := browser.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	offer, _ := browser.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(browser)
	_ = browser.SetLocalDescription(offer)
	<-gathered

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bridge, answer, err := newBrowserBridge(ctx, browser.LocalDescription().SDP, bridgeHooks{mic: newMicSource(nil)}, MediaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	if !strings.Contains(answer, " 10.1.0.1 ") {
		t.Fatalf("answer has no 10.1.0.1 host candidate:\n%s", answer)
	}
}

func TestMarkRingingOnlyFromCalling(t *testing.T) {
	s := &Session{state: StateCalling, mic: newMicSource(nil), sink: &peerSink{}, finished: make(chan struct{})}
	s.markRinging()
	if s.state != StateRinging || s.ringingAt.IsZero() {
		t.Fatalf("calling -> ringing expected, got %s", s.state)
	}
	s.state = StateActive
	s.markRinging()
	if s.state != StateActive {
		t.Fatalf("late preaccept moved an active call to %s", s.state)
	}
}

// TestBrowserBridgeVideoLoopback checks the H.264 passthrough: camera RTP from the
// browser comes out as Annex-B access units (what meowcaller sends to WhatsApp), and
// access units from WhatsApp reach the browser as RTP.
func TestBrowserBridgeVideoLoopback(t *testing.T) {
	api, err := newWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	browser, err := api.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer browser.Close()
	audio, _ := webrtc.NewTrackLocalStaticSample(webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1}, "mic", "browser")
	cam, _ := webrtc.NewTrackLocalStaticSample(h264Capability, "cam", "browser")
	if _, err := browser.AddTrack(audio); err != nil {
		t.Fatal(err)
	}
	if _, err := browser.AddTrack(cam); err != nil {
		t.Fatal(err)
	}
	var fromWA atomic.Uint64
	browser.OnTrack(func(tr *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		if tr.Kind() != webrtc.RTPCodecTypeVideo {
			return
		}
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
			fromWA.Add(1)
		}
	})
	connected := make(chan struct{})
	browser.OnConnectionStateChange(func(st webrtc.PeerConnectionState) {
		if st == webrtc.PeerConnectionStateConnected {
			close(connected)
		}
	})
	offer, _ := browser.CreateOffer(nil)
	gathered := webrtc.GatheringCompletePromise(browser)
	_ = browser.SetLocalDescription(offer)
	<-gathered

	var idrUnits atomic.Uint64
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bridge, answer, err := newBrowserBridge(ctx, browser.LocalDescription().SDP, bridgeHooks{
		mic: newMicSource(nil),
		onVideo: func(au []byte, _ time.Duration) {
			if bytes.Contains(au, []byte{0, 0, 0, 1, 0x65}) || bytes.Contains(au, []byte{0, 0, 1, 0x65}) {
				idrUnits.Add(1)
			}
		},
	}, MediaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	if !bridge.HasVideo() {
		t.Fatal("video was not negotiated")
	}
	if err := browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(15 * time.Second):
		t.Fatal("browser peer never connected")
	}

	sps := []byte{0, 0, 0, 1, 0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01, 0x40, 0x16, 0xe8}
	pps := []byte{0, 0, 0, 1, 0x68, 0xce, 0x3c, 0x80}
	idr := append([]byte{0, 0, 0, 1, 0x65, 0x88, 0x84}, bytes.Repeat([]byte{0x5a}, 3000)...) // forces FU-A
	au := append(append(append([]byte{}, sps...), pps...), idr...)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && (idrUnits.Load() < 3 || fromWA.Load() < 10) {
		_ = cam.WriteSample(media.Sample{Data: au, Duration: 33 * time.Millisecond})
		bridge.SendVideo(au)
		time.Sleep(33 * time.Millisecond)
	}
	if idrUnits.Load() < 3 {
		t.Fatalf("browser camera did not come out as Annex-B IDR access units: %d", idrUnits.Load())
	}
	if fromWA.Load() < 10 {
		t.Fatalf("WhatsApp video did not reach the browser: %d RTP packets", fromWA.Load())
	}
}

func TestOfferHasVideo(t *testing.T) {
	if !offerHasVideo("v=0\r\nm=audio 9 UDP\r\nm=video 9 UDP/TLS/RTP/SAVPF 102\r\n") || offerHasVideo("v=0\r\nm=audio 9 UDP\r\n") {
		t.Fatal("offerHasVideo mismatch")
	}
}

func TestEndReason(t *testing.T) {
	for raw, want := range map[string]string{"rejected": "rejected", "hangup": "local_hangup", "server:403": "failed", "offer_failed": "failed"} {
		if got := endReason(raw, true); got != want {
			t.Fatalf("%s: got %s want %s", raw, got, want)
		}
	}
	if endReason("", false) != "remote_cancelled" || endReason("", true) != "remote_hangup" {
		t.Fatal("unanswered/answered remote end mismatch")
	}
}

func TestIncomingEndReason(t *testing.T) {
	cases := []struct {
		raw             string
		answered, local bool
		want            string
	}{
		{"ring_timeout", false, true, "missed"},
		{"", false, false, "missed"},
		{"rejected", false, true, "rejected"},
		{"rejected", false, false, "rejected_elsewhere"},
		{"accepted_elsewhere", false, false, "answered_elsewhere"},
		{"hangup", true, true, "local_hangup"},
		{"", true, false, "remote_hangup"},
	}
	for _, c := range cases {
		if got := incomingEndReason(c.raw, endReason(c.raw, c.answered), c.answered, c.local); got != c.want {
			t.Fatalf("%+v: got %s", c, got)
		}
	}
}

func TestResolveCallerPhoneJID(t *testing.T) {
	from, lid, chat := resolveCaller(nil, types.NewADJID("5511988887777", 0, 5))
	if from != "5511988887777" || lid != "" || chat != "5511988887777@s.whatsapp.net" {
		t.Fatalf("got %q %q %q", from, lid, chat)
	}
	from, lid, chat = resolveCaller(nil, types.NewJID("68556452577459", types.HiddenUserServer))
	if from != "" || lid != "68556452577459@lid" || chat != lid {
		t.Fatalf("unmapped LID: got %q %q %q", from, lid, chat)
	}
}

func TestWebhookBodyNumbersAreDigits(t *testing.T) {
	if digitsOnly("+55 (11) 98888-7777") != "5511988887777" || digitsOnly("5511988887777:3@s.whatsapp.net") != "5511988887777" {
		t.Fatal("digitsOnly")
	}
	out := WebhookBody(&Snapshot{CallID: "A", Direction: "outgoing", To: "5511988887777"}, StateCalling)["payload"].(map[string]any)
	if out["to"] != "5511988887777" || out["from"] != nil {
		t.Fatalf("outgoing payload: %v", out)
	}
	in := WebhookBody(&Snapshot{CallID: "B", Direction: "incoming", From: "5511977776666", FromLID: "1@lid"}, StateRinging)["payload"].(map[string]any)
	if in["from"] != "5511977776666" || in["from_lid"] != "1@lid" || in["to"] != nil || in["direction"] != "incoming" {
		t.Fatalf("incoming payload: %v", in)
	}
}

func TestAnswerAndRejectNeedARingingIncomingCall(t *testing.T) {
	if _, err := Answer("nope"); err != ErrNotFound {
		t.Fatalf("unknown call: %v", err)
	}
	s := &Session{id: "OUT1", direction: "outgoing", state: StateRinging, mic: newMicSource(nil), sink: &peerSink{}}
	sessionsMu.Lock()
	sessions[s.id] = s
	sessionsMu.Unlock()
	t.Cleanup(func() { sessionsMu.Lock(); delete(sessions, s.id); sessionsMu.Unlock() })
	if _, err := Answer("OUT1"); !errors.Is(err, ErrState) {
		t.Fatalf("answer outgoing: %v", err)
	}
	if _, err := Reject("OUT1"); !errors.Is(err, ErrState) {
		t.Fatalf("reject outgoing: %v", err)
	}
}
