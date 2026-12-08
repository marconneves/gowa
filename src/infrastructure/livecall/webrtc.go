package livecall

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/gotranspile/g722"
	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/rtcp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/samplebuilder"
	"github.com/sirupsen/logrus"
)

// browserBridge is one WebRTC peer connection between the operator's browser and the
// call.
//
// Audio uses G.722 on the browser leg: wideband 16 kHz like WhatsApp's MLow, supported
// by every mainstream browser, with a pure-Go codec (no libopus/CGO). meowcaller
// transcodes MLow <-> 16 kHz PCM.
//
// Video is H.264 end to end: meowcaller carries encoded access units and never touches
// pixels, so browser RTP is depacketized into Annex-B access units for WhatsApp, and
// WhatsApp access units are packetized back for the browser. No transcoding.
type browserBridge struct {
	pc         *webrtc.PeerConnection
	audioTrack *webrtc.TrackLocalStaticSample
	videoTrack *webrtc.TrackLocalStaticSample

	encMu  sync.Mutex
	enc    *g722.Encoder
	pcmBuf []int16
	outBuf []byte

	videoMu       sync.Mutex
	lastVideoOut  time.Time
	remoteVideoSS atomic.Uint32 // browser camera SSRC, for PLI

	closed       atomic.Bool
	rxPkts       atomic.Uint64
	txFrames     atomic.Uint64
	rxVideoUnits atomic.Uint64
	txVideoUnits atomic.Uint64
	state        atomic.Value // webrtc.PeerConnectionState string
}

// bridgeHooks connects the bridge to the call.
type bridgeHooks struct {
	mic *micSource
	// onVideo receives each Annex-B access unit from the browser camera.
	onVideo func(accessUnit []byte, duration time.Duration)
}

const (
	g722FrameDur  = 20 * time.Millisecond
	h264FmtpLine  = "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f"
	h264ClockRate = 90000
)

var h264Capability = webrtc.RTPCodecCapability{
	MimeType: webrtc.MimeTypeH264, ClockRate: h264ClockRate, SDPFmtpLine: h264FmtpLine,
	RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}, {Type: "ccm", Parameter: "fir"}},
}

func newWebRTCAPI() (*webrtc.API, error) {
	me := &webrtc.MediaEngine{}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{
		RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1},
		PayloadType:        9,
	}, webrtc.RTPCodecTypeAudio); err != nil {
		return nil, err
	}
	if err := me.RegisterCodec(webrtc.RTPCodecParameters{RTPCodecCapability: h264Capability, PayloadType: 102}, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, err
	}
	ir := &interceptor.Registry{}
	if err := webrtc.RegisterDefaultInterceptors(me, ir); err != nil {
		return nil, err
	}
	se, err := iceSettings()
	if err != nil {
		return nil, err
	}
	return webrtc.NewAPI(webrtc.WithMediaEngine(me), webrtc.WithInterceptorRegistry(ir), webrtc.WithSettingEngine(se)), nil
}

var (
	muxOnce sync.Once
	udpMux  ice.UDPMux
	tcpMux  ice.TCPMux
	muxErr  error
)

// iceSettings applies WHATSAPP_CALL_AUDIO_ICE_IPS (announced host candidates, for a
// LAN/VPN address that is not a local interface) and WHATSAPP_CALL_AUDIO_ICE_PORT
// (all browser media on one UDP+TCP port, opened once per process).
func iceSettings() (webrtc.SettingEngine, error) {
	var se webrtc.SettingEngine
	if ips := config.WhatsappCallAudioICEIPs; len(ips) > 0 {
		se.SetNAT1To1IPs(ips, webrtc.ICECandidateTypeHost)
	}
	if port := config.WhatsappCallAudioICEPort; port > 0 {
		muxOnce.Do(func() {
			udp, err := net.ListenUDP("udp4", &net.UDPAddr{Port: port})
			if err != nil {
				muxErr = fmt.Errorf("ice udp port %d: %w", port, err)
				return
			}
			tcp, err := net.ListenTCP("tcp4", &net.TCPAddr{Port: port})
			if err != nil {
				udp.Close()
				muxErr = fmt.Errorf("ice tcp port %d: %w", port, err)
				return
			}
			udpMux = webrtc.NewICEUDPMux(nil, udp)
			tcpMux = webrtc.NewICETCPMux(nil, tcp, 64)
			logrus.Infof("livecall: browser WebRTC media on udp/tcp port %d", port)
		})
		if muxErr != nil {
			return se, muxErr
		}
		se.SetICEUDPMux(udpMux)
		se.SetICETCPMux(tcpMux)
		se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeTCP4})
	}
	return se, nil
}

// offerHasVideo reports whether the browser offered a video m-line.
func offerHasVideo(sdp string) bool {
	return strings.Contains(sdp, "\nm=video ") || strings.HasPrefix(sdp, "m=video ")
}

// newBrowserBridge answers the browser's SDP offer. The answer is returned only after
// ICE gathering completes, so the browser needs no trickle-ICE channel. A video track
// is negotiated only when the offer carries video.
func newBrowserBridge(ctx context.Context, offerSDP string, hooks bridgeHooks, opts MediaOptions) (*browserBridge, string, error) {
	api, err := newWebRTCAPI()
	if err != nil {
		return nil, "", err
	}
	pc, err := api.NewPeerConnection(opts.peerConfiguration())
	if err != nil {
		// pion's configuration errors name the problem, not the credentials.
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidICE, err)
	}
	b := &browserBridge{pc: pc, enc: g722.NewEncoder(g722.Rate64000, 0)}
	b.state.Store("new")
	fail := func(err error) (*browserBridge, string, error) {
		pc.Close()
		return nil, "", err
	}

	pc.OnTrack(func(remote *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		switch remote.Kind() {
		case webrtc.RTPCodecTypeAudio:
			b.readAudio(remote, hooks.mic)
		case webrtc.RTPCodecTypeVideo:
			b.readVideo(remote, hooks.onVideo)
		}
	})
	pc.OnConnectionStateChange(func(s webrtc.PeerConnectionState) {
		b.state.Store(s.String())
		logrus.Infof("livecall: browser WebRTC state %s", s)
	})

	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offerSDP}); err != nil {
		return fail(fmt.Errorf("set remote description: %w", err))
	}
	// Tracks added after the offer reuse the browser's transceivers (sendrecv).
	audioTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeG722, ClockRate: 8000, Channels: 1},
		"whatsapp-audio", "gowa-call",
	)
	if err != nil {
		return fail(err)
	}
	if err := b.addTrack(audioTrack); err != nil {
		return fail(err)
	}
	b.audioTrack = audioTrack
	if offerHasVideo(offerSDP) {
		videoTrack, err := webrtc.NewTrackLocalStaticSample(h264Capability, "whatsapp-video", "gowa-call")
		if err != nil {
			return fail(err)
		}
		if err := b.addTrack(videoTrack); err != nil {
			return fail(err)
		}
		b.videoTrack = videoTrack
	}

	answer, err := pc.CreateAnswer(nil)
	if err != nil {
		return fail(fmt.Errorf("create answer: %w", err))
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err := pc.SetLocalDescription(answer); err != nil {
		return fail(fmt.Errorf("set local description: %w", err))
	}
	answerSDP, err := waitForCandidates(ctx, pc, gathered, len(opts.ICEServers) > 0)
	if err != nil {
		if len(opts.ICEServers) > 0 {
			err = fmt.Errorf("%w: %v", ErrRelayUnavailable, err)
		}
		return fail(err)
	}
	if opts.RelayOnly && !strings.Contains(answerSDP, " typ relay") {
		// With policy relay and no relay candidate the browser can never connect:
		// fail now (bad/expired TURN credentials or unreachable TURN server).
		return fail(fmt.Errorf("%w: no relay candidate was allocated (check ice_servers reachability and credentials)", ErrRelayUnavailable))
	}
	return b, answerSDP, nil
}

// relayGrace is how long to keep gathering after the first relay candidate. TURN
// providers hand out many URLs (UDP/TCP/TLS on 3478, 53, 80, 443, 5349); one blocked
// port must not hold the answer until the deadline once a relay is already usable.
var relayGrace = 700 * time.Millisecond

// waitForCandidates returns the local SDP once ICE gathering completes. With ICE
// servers it returns early, relayGrace after the first relay candidate, and on the
// deadline it still returns the candidates gathered so far if there are any.
func waitForCandidates(ctx context.Context, pc *webrtc.PeerConnection, gathered <-chan struct{}, withServers bool) (string, error) {
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var relayAt time.Time
	for {
		select {
		case <-gathered:
			return pc.LocalDescription().SDP, nil
		case <-ctx.Done():
			if sdp := pc.LocalDescription().SDP; strings.Contains(sdp, "a=candidate:") {
				logrus.Warn("livecall: ICE gathering incomplete at the deadline; answering with the candidates gathered so far")
				return sdp, nil
			}
			return "", errors.New("ICE gathering timed out")
		case <-tick.C:
			if !withServers {
				continue
			}
			if relayAt.IsZero() {
				if strings.Contains(pc.LocalDescription().SDP, " typ relay") {
					relayAt = time.Now()
				}
			} else if time.Since(relayAt) >= relayGrace {
				return pc.LocalDescription().SDP, nil
			}
		}
	}
}

// selectedCandidates reports the local/remote candidate types of the active ICE pair
// ("host", "srflx", "relay"), or "" before ICE connects.
func (b *browserBridge) selectedCandidates() (local, remote string) {
	for _, sender := range b.pc.GetSenders() {
		dtls := sender.Transport()
		if dtls == nil || dtls.ICETransport() == nil {
			continue
		}
		pair, err := dtls.ICETransport().GetSelectedCandidatePair()
		if err != nil || pair == nil || pair.Local == nil || pair.Remote == nil {
			continue
		}
		return pair.Local.Typ.String(), pair.Remote.Typ.String()
	}
	return "", ""
}

func (b *browserBridge) addTrack(track webrtc.TrackLocal) error {
	sender, err := b.pc.AddTrack(track)
	if err != nil {
		return err
	}
	go func() { // drain RTCP so the sender's interceptors keep running
		buf := make([]byte, 1500)
		for {
			if _, _, err := sender.Read(buf); err != nil {
				return
			}
		}
	}()
	return nil
}

func (b *browserBridge) readAudio(remote *webrtc.TrackRemote, mic *micSource) {
	logrus.Infof("livecall: browser audio track up (%s)", remote.Codec().MimeType)
	dec := g722.NewDecoder(g722.Rate64000, 0)
	pcm := make([]int16, 4096)
	for {
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		b.rxPkts.Add(1)
		if len(pkt.Payload) == 0 || mic == nil {
			continue
		}
		if need := len(pkt.Payload) * 2; need > len(pcm) {
			pcm = make([]int16, need)
		}
		n := dec.Decode(pcm, pkt.Payload)
		samples := make([]float32, n)
		for i := 0; i < n; i++ {
			samples[i] = s16ToFloat(pcm[i])
		}
		mic.Push(samples)
	}
}

func (b *browserBridge) readVideo(remote *webrtc.TrackRemote, onVideo func([]byte, time.Duration)) {
	logrus.Infof("livecall: browser video track up (%s)", remote.Codec().MimeType)
	b.remoteVideoSS.Store(uint32(remote.SSRC()))
	b.RequestKeyframe()
	sb := samplebuilder.New(256, &codecs.H264Packet{}, h264ClockRate)
	for {
		pkt, _, err := remote.ReadRTP()
		if err != nil {
			return
		}
		sb.Push(pkt)
		for s := sb.Pop(); s != nil; s = sb.Pop() {
			b.rxVideoUnits.Add(1)
			if onVideo != nil && len(s.Data) > 0 {
				onVideo(s.Data, s.Duration)
			}
		}
	}
}

// RequestKeyframe asks the browser encoder for an IDR (WhatsApp drops video until one).
func (b *browserBridge) RequestKeyframe() {
	if b == nil || b.closed.Load() {
		return
	}
	if ssrc := b.remoteVideoSS.Load(); ssrc != 0 {
		_ = b.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: ssrc}})
	}
}

// HasVideo reports whether video was negotiated with the browser.
func (b *browserBridge) HasVideo() bool { return b != nil && b.videoTrack != nil }

// SendVideo forwards one Annex-B access unit from WhatsApp to the browser.
func (b *browserBridge) SendVideo(accessUnit []byte) {
	if b == nil || b.closed.Load() || b.videoTrack == nil || len(accessUnit) == 0 {
		return
	}
	b.videoMu.Lock()
	now := time.Now()
	dur := 33 * time.Millisecond
	if !b.lastVideoOut.IsZero() {
		if d := now.Sub(b.lastVideoOut); d > 0 && d < time.Second {
			dur = d
		}
	}
	b.lastVideoOut = now
	b.videoMu.Unlock()
	data := append([]byte(nil), accessUnit...)
	if err := b.videoTrack.WriteSample(media.Sample{Data: data, Duration: dur}); err == nil {
		b.txVideoUnits.Add(1)
	}
}

// Send encodes one 60 ms 16 kHz frame of the peer's audio and writes it to the browser
// as three 20 ms G.722 samples.
func (b *browserBridge) Send(frame []float32) {
	if b == nil || b.closed.Load() {
		return
	}
	b.encMu.Lock()
	defer b.encMu.Unlock()
	if cap(b.pcmBuf) < len(frame) {
		b.pcmBuf = make([]int16, len(frame))
		b.outBuf = make([]byte, len(frame)/2)
	}
	pcm := b.pcmBuf[:len(frame)]
	for i, v := range frame {
		pcm[i] = floatToS16(v)
	}
	n := b.enc.Encode(b.outBuf, pcm)
	out := b.outBuf[:n]
	const chunk = sampleRate / 50 / 2 // 20 ms of G.722 = 320 samples = 160 bytes
	for off := 0; off < len(out); off += chunk {
		end := off + chunk
		if end > len(out) {
			end = len(out)
		}
		data := append([]byte(nil), out[off:end]...)
		if err := b.audioTrack.WriteSample(media.Sample{Data: data, Duration: g722FrameDur}); err != nil {
			return
		}
	}
	b.txFrames.Add(1)
}

func (b *browserBridge) Close() {
	if b == nil || !b.closed.CompareAndSwap(false, true) {
		return
	}
	_ = b.pc.Close()
}
