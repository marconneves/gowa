// Package livecall is the EXPERIMENTAL proof of concept for outbound WhatsApp voice
// calls with browser audio. It wraps github.com/purpshell/meowcaller (an unofficial
// re-implementation of the WhatsApp VoIP stack on top of whatsmeow) and bridges the
// call's 16 kHz PCM to a browser over WebRTC (pion).
//
// It is disabled unless config.WhatsappCallAudio is set: meowcaller installs a
// reflection hook into whatsmeow's unexported node handlers, and an unofficial VoIP
// client carries a real account-ban risk.
package livecall

import (
	"context"
	"os"
	"sync"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/purpshell/meowcaller"
	"github.com/rs/zerolog"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types/events"
)

// EventForwarder delivers a webhook payload (same envelope as the other GoWA events).
// The whatsapp package injects its configured-webhook forwarder to avoid an import cycle.
type EventForwarder func(ctx context.Context, payload map[string]any, eventName string) error

var (
	registryMu sync.Mutex
	callers    = map[*whatsmeow.Client]*meowcaller.Client{}
	forwarder  EventForwarder
)

// SetEventForwarder registers the webhook forwarder used for call.state events.
func SetEventForwarder(fn EventForwarder) {
	registryMu.Lock()
	forwarder = fn
	registryMu.Unlock()
}

func getForwarder() EventForwarder {
	registryMu.Lock()
	defer registryMu.Unlock()
	return forwarder
}

// Attach wraps a freshly created whatsmeow client with a meowcaller client. It must
// run BEFORE the whatsmeow client connects: meowcaller intercepts <ack class="call">
// and <call> nodes by patching the client's handler map, which is only safe before
// the receive loop starts. It is a no-op when the feature is disabled.
func Attach(wa *whatsmeow.Client) {
	if !config.WhatsappCallAudio || wa == nil {
		return
	}
	registryMu.Lock()
	defer registryMu.Unlock()
	if _, ok := callers[wa]; ok {
		return
	}
	level := zerolog.InfoLevel
	if config.AppDebug {
		level = zerolog.DebugLevel
	}
	logger := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr}).Level(level).With().
		Timestamp().Str("module", "meowcaller").Logger()
	caller := meowcaller.NewClient(wa, meowcaller.WithLogger(logger))
	caller.OnIncomingCall(func(call *meowcaller.Call) { handleIncoming(wa, call) })
	callers[wa] = caller
	// meowcaller only reports Ringing while the call is still in Calling, but relay
	// media usually starts before the callee's preaccept, so map preaccept ourselves.
	wa.AddEventHandler(func(evt any) {
		if pa, ok := evt.(*events.CallPreAccept); ok {
			if s := Get(pa.CallID); s != nil {
				s.markRinging()
			}
		}
	})
	logrus.Warn("livecall: EXPERIMENTAL meowcaller VoIP client attached to a WhatsApp device")
}

func callerFor(wa *whatsmeow.Client) (*meowcaller.Client, bool) {
	registryMu.Lock()
	defer registryMu.Unlock()
	c, ok := callers[wa]
	return c, ok
}
