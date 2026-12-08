package livecall

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	"github.com/gotranspile/g722"
	"github.com/pion/turn/v5"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/sirupsen/logrus"
)

const (
	turnUser   = "1764400000:gowa-test"
	turnSecret = "s3cr3t-turn-credential-XYZ"
	turnRealm  = "gowa.test"
)

// startTURN runs a pion TURN server on loopback UDP and TCP. relayed counts the
// allocations, so a test can prove media went through the relay.
func startTURN(t *testing.T) (udpAddr, tcpAddr string, allocations *atomic.Int64) {
	t.Helper()
	udp, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcp, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	key := turn.GenerateAuthKey(turnUser, turnRealm, turnSecret)
	allocations = &atomic.Int64{}
	gen := func() turn.RelayAddressGenerator {
		return &turn.RelayAddressGeneratorStatic{RelayAddress: net.ParseIP("127.0.0.1"), Address: "127.0.0.1"}
	}
	srv, err := turn.NewServer(turn.ServerConfig{
		Realm: turnRealm,
		AuthHandler: func(ra *turn.RequestAttributes) (string, []byte, bool) {
			if ra.Username != turnUser {
				return "", nil, false
			}
			return ra.Username, key, true
		},
		EventHandler: turn.EventHandler{
			OnAllocationCreated: func(_, _ net.Addr, _, _, _ string, _ net.Addr, _ int) { allocations.Add(1) },
		},
		PacketConnConfigs: []turn.PacketConnConfig{{PacketConn: udp, RelayAddressGenerator: gen()}},
		ListenerConfigs:   []turn.ListenerConfig{{Listener: tcp, RelayAddressGenerator: gen()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	return udp.LocalAddr().String(), tcp.Addr().String(), allocations
}

// TestBrowserBridgeThroughTURN proves the call media works when both sides may only
// use the TURN relay (ice_transport_policy "relay"): no host or srflx path exists, as
// for a GoWA behind an HTTP-only tunnel and a browser that cannot receive inbound.
func TestBrowserBridgeThroughTURN(t *testing.T) {
	udpAddr, tcpAddr, allocations := startTURN(t)
	for _, tc := range []struct{ name, url string }{
		{"udp", "turn:" + udpAddr + "?transport=udp"},
		{"tcp", "turn:" + tcpAddr + "?transport=tcp"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := allocations.Load()
			servers := []ICEServer{{URLs: []string{tc.url}, Username: turnUser, Credential: turnSecret}}
			opts, err := NewMediaOptions(servers, "relay")
			if err != nil {
				t.Fatal(err)
			}
			runRelayLoopback(t, opts)
			if got := allocations.Load() - before; got < 2 {
				t.Fatalf("expected a TURN allocation per side, got %d", got)
			}
		})
	}
}

func runRelayLoopback(t *testing.T, opts MediaOptions) {
	t.Helper()
	api, err := newWebRTCAPI()
	if err != nil {
		t.Fatal(err)
	}
	// The "browser" has its own TURN config, as the CRM issues separate credentials.
	browser, err := api.NewPeerConnection(opts.peerConfiguration())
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
		for {
			if _, _, err := tr.ReadRTP(); err != nil {
				return
			}
			heard.Add(1)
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
	offerSDP := browser.LocalDescription().SDP
	if !strings.Contains(offerSDP, " typ relay") || strings.Contains(offerSDP, " typ host") {
		t.Fatalf("browser offer should carry only relay candidates:\n%s", offerSDP)
	}

	// Capture GoWA's logs during setup to prove the credential never reaches them.
	var logs bytes.Buffer
	prevOut := logrus.StandardLogger().Out
	logrus.SetOutput(&logs)
	defer logrus.SetOutput(prevOut)

	mic := newMicSource(nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	bridge, answer, err := newBrowserBridge(ctx, offerSDP, bridgeHooks{mic: mic}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	if strings.Contains(answer, " typ host") || strings.Contains(answer, " typ srflx") {
		t.Fatalf("answer leaks non-relay candidates:\n%s", answer)
	}
	if err := browser.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-connected:
	case <-time.After(15 * time.Second):
		t.Fatal("browser never connected through the relay")
	}

	enc := g722.NewEncoder(g722.Rate64000, 0)
	var ph, ph2 float64
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) && (mic.pushed.Load() < sampleRate/2 || heard.Load() < 10) {
		pcmF := tone(320, 440, &ph)
		pcm := make([]int16, len(pcmF))
		for i, v := range pcmF {
			pcm[i] = floatToS16(v)
		}
		out := make([]byte, 160)
		n := enc.Encode(out, pcm)
		_ = micTrack.WriteSample(media.Sample{Data: out[:n], Duration: 20 * time.Millisecond})
		bridge.Send(tone(frameSamples/3, 880, &ph2))
		time.Sleep(20 * time.Millisecond)
	}
	if mic.pushed.Load() < sampleRate/2 {
		t.Fatalf("browser audio did not reach GoWA through TURN: %d samples", mic.pushed.Load())
	}
	if heard.Load() < 10 {
		t.Fatalf("GoWA audio did not reach the browser through TURN: %d packets", heard.Load())
	}
	local, remote := bridge.selectedCandidates()
	if local != "relay" || remote != "relay" {
		t.Fatalf("selected pair is %s/%s, want relay/relay", local, remote)
	}
	if strings.Contains(logs.String(), turnSecret) || strings.Contains(logs.String(), turnUser) {
		t.Fatalf("TURN credential leaked to logs:\n%s", logs.String())
	}
}

func TestRelayPolicyFailsWithBadCredential(t *testing.T) {
	udpAddr, _, _ := startTURN(t)
	opts, err := NewMediaOptions([]ICEServer{{URLs: []string{"turn:" + udpAddr}, Username: turnUser, Credential: "wrong"}}, "relay")
	if err != nil {
		t.Fatal(err)
	}
	api, _ := newWebRTCAPI()
	browser, _ := api.NewPeerConnection(webrtc.Configuration{})
	defer browser.Close()
	if _, err := browser.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	offer, _ := browser.CreateOffer(nil)
	_ = browser.SetLocalDescription(offer)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _, err = newBrowserBridge(ctx, offer.SDP, bridgeHooks{mic: newMicSource(nil)}, opts)
	if !errors.Is(err, ErrRelayUnavailable) {
		t.Fatalf("want ErrRelayUnavailable, got %v", err)
	}
	if strings.Contains(err.Error(), "wrong") || strings.Contains(err.Error(), turnUser) {
		t.Fatalf("error leaks credentials: %v", err)
	}
}

func TestNewMediaOptionsValidation(t *testing.T) {
	turnSrv := ICEServer{URLs: []string{"turns:turn.example.com:5349?transport=tcp"}, Username: "u", Credential: "p"}
	cases := []struct {
		name    string
		servers []ICEServer
		policy  string
		wantErr bool
	}{
		{"none", nil, "", false},
		{"all with turn", []ICEServer{turnSrv}, "all", false},
		{"relay with turn", []ICEServer{turnSrv}, "RELAY", false},
		{"relay without servers", nil, "relay", true},
		{"relay with only stun", []ICEServer{{URLs: []string{"stun:stun.example.com:3478"}}}, "relay", true},
		{"bad policy", []ICEServer{turnSrv}, "public", true},
		{"bad scheme", []ICEServer{{URLs: []string{"http://x"}}}, "", true},
		{"turn without credential", []ICEServer{{URLs: []string{"turn:x:3478"}}}, "", true},
		{"empty urls", []ICEServer{{Username: "u", Credential: "p"}}, "", true},
	}
	prev := envICEServers
	envICEServers = func() ([]ICEServer, error) { return nil, nil }
	defer func() { envICEServers = prev }()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewMediaOptions(tc.servers, tc.policy)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if err != nil && !errors.Is(err, ErrInvalidICE) {
				t.Fatalf("error is not ErrInvalidICE: %v", err)
			}
		})
	}
}

func TestNewMediaOptionsEnvFallback(t *testing.T) {
	prev := envICEServers
	defer func() { envICEServers = prev }()
	envICEServers = func() ([]ICEServer, error) {
		return []ICEServer{{URLs: []string{"turn:env.example.com:3478"}, Username: "u", Credential: "p"}}, nil
	}
	opts, err := NewMediaOptions(nil, "relay")
	if err != nil || len(opts.ICEServers) != 1 || !opts.RelayOnly {
		t.Fatalf("env fallback not used: %+v %v", opts, err)
	}
	// Request servers win over the env.
	opts, _ = NewMediaOptions([]ICEServer{{URLs: []string{"stun:req.example.com"}}}, "")
	if opts.ICEServers[0].URLs[0] != "stun:req.example.com" {
		t.Fatalf("request servers did not take precedence")
	}
}

func TestICECredentialRedaction(t *testing.T) {
	srv := ICEServer{URLs: []string{"turn:t.example.com:3478"}, Username: turnUser, Credential: turnSecret}
	opts := MediaOptions{ICEServers: []ICEServer{srv}, RelayOnly: true}
	req := domainCall.CallMediaRequest{
		SDP:                "v=0",
		ICETransportPolicy: "relay",
		ICEServers:         []domainCall.ICEServer{{URLs: domainCall.ICEURLs{"turn:t.example.com"}, Username: turnUser, Credential: turnSecret}},
	}
	for _, s := range []string{
		fmt.Sprint(srv), fmt.Sprintf("%+v", srv), fmt.Sprintf("%#v", srv),
		fmt.Sprint(opts), fmt.Sprintf("%+v", opts), fmt.Sprintf("%#v", opts),
		fmt.Sprint(req), fmt.Sprintf("%+v", req), fmt.Sprintf("%#v", req), fmt.Sprintf("%v", &req),
	} {
		if strings.Contains(s, turnSecret) || strings.Contains(s, turnUser) {
			t.Fatalf("credential printed: %s", s)
		}
		if !strings.Contains(s, "t.example.com") {
			t.Fatalf("URL should stay visible for debugging: %s", s)
		}
	}
}

func TestCallMediaRequestURLsStringOrArray(t *testing.T) {
	var req domainCall.CallMediaRequest
	body := `{"sdp":"v=0","ice_transport_policy":"relay","ice_servers":[
		{"urls":"turn:a.example.com:3478","username":"u","credential":"p"},
		{"urls":["turn:b.example.com:3478?transport=udp","turns:b.example.com:5349?transport=tcp"],"username":"u","credential":"p"}]}`
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	if len(req.ICEServers) != 2 || len(req.ICEServers[0].URLs) != 1 || len(req.ICEServers[1].URLs) != 2 {
		t.Fatalf("bad parse: %v", req)
	}
	if err := json.Unmarshal([]byte(`{"ice_servers":[{"urls":42}]}`), &req); err == nil {
		t.Fatal("numeric urls should fail")
	}
}

// TestRelayWithUnresponsiveTURNURL mirrors a provider list where one URL hangs (a
// blocked port): the answer must come back with the working relay well before the
// deadline instead of failing the call.
func TestRelayWithUnresponsiveTURNURL(t *testing.T) {
	udpAddr, _, _ := startTURN(t)
	hang, err := net.Listen("tcp4", "127.0.0.1:0") // accepts, never answers
	if err != nil {
		t.Fatal(err)
	}
	defer hang.Close()
	go func() {
		for {
			c, err := hang.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	opts, err := NewMediaOptions([]ICEServer{{
		URLs:     []string{"turn:" + hang.Addr().String() + "?transport=tcp", "turn:" + udpAddr + "?transport=udp"},
		Username: turnUser, Credential: turnSecret,
	}}, "relay")
	if err != nil {
		t.Fatal(err)
	}
	api, _ := newWebRTCAPI()
	browser, _ := api.NewPeerConnection(webrtc.Configuration{})
	defer browser.Close()
	if _, err := browser.AddTransceiverFromKind(webrtc.RTPCodecTypeAudio); err != nil {
		t.Fatal(err)
	}
	offer, _ := browser.CreateOffer(nil)
	_ = browser.SetLocalDescription(offer)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	bridge, answer, err := newBrowserBridge(ctx, offer.SDP, bridgeHooks{mic: newMicSource(nil)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer bridge.Close()
	if !strings.Contains(answer, " typ relay") {
		t.Fatal("answer has no relay candidate")
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("answer waited %s for the unresponsive TURN URL", took)
	}
}
