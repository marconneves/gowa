package livecall

import (
	"context"
	"fmt"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	"github.com/purpshell/meowcaller"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

// Incoming calls. meowcaller preaccepts every 1:1 offer and hands us the Call; GOWA
// keeps it ringing until an operator answers from a browser (POST /call/{id}/answer)
// or declines it (POST /call/{id}/reject). GOWA never declines on its own: an
// unanswered call ends as "missed" while the phone keeps ringing elsewhere.
//
// WHATSAPP_AUTO_REJECT_CALL keeps priority (the existing call.offer handler rejects
// it), and a device that already has a call leaves new offers to the phone.

// handleIncoming registers a ringing incoming call for the device.
func handleIncoming(wa *whatsmeow.Client, call *meowcaller.Call) {
	if !config.WhatsappCallAudio || config.WhatsappAutoRejectCall || call == nil {
		return
	}
	if _, isGroup := call.GroupState(); isGroup {
		return // group calls are not exposed
	}
	dev := DeviceKey(wa)
	sessionsMu.Lock()
	pruneLocked()
	if id, busy := activeByDev[dev]; busy {
		sessionsMu.Unlock()
		logrus.Infof("livecall: incoming call %s left to the phone: device busy with %s", call.ID(), id)
		return
	}
	activeByDev[dev] = call.ID()
	sessionsMu.Unlock()

	from, fromLID, chatJID := resolveCaller(wa, call.Peer())
	now := time.Now()
	s := &Session{
		id: call.ID(), deviceID: dev, direction: "incoming", from: from, fromLID: fromLID, chatJID: chatJID,
		video: call.IsVideo(), state: StateRinging, startedAt: now, ringingAt: now,
		finished: make(chan struct{}), wa: wa, call: call,
	}
	s.mic = newMicSource(nil)
	s.sink = &peerSink{}
	s.startRecording()

	sessionsMu.Lock()
	sessions[s.id] = s
	sessionsMu.Unlock()

	s.wire()
	logrus.Infof("livecall: incoming %s call %s for %s", kind(s.video), s.id, dev)
	s.emit(StateRinging)
	go s.ringWatchdog()
}

// resolveCaller maps the caller (usually a LID) to a phone number when the device's LID
// store knows it.
func resolveCaller(wa *whatsmeow.Client, peer types.JID) (from, fromLID, chatJID string) {
	peer = peer.ToNonAD()
	if peer.Server == types.HiddenUserServer {
		fromLID = peer.String()
		if wa != nil && wa.Store != nil && wa.Store.LIDs != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			pn, err := wa.Store.LIDs.GetPNForLID(ctx, peer)
			cancel()
			if err == nil && !pn.IsEmpty() {
				return pn.User, fromLID, pn.ToNonAD().String()
			}
		}
		return "", fromLID, fromLID
	}
	return peer.User, "", peer.String()
}

// incomingEndReason refines the end reason of an incoming call.
func incomingEndReason(raw, generic string, answered, localEnd bool) string {
	switch {
	case generic == "answered_elsewhere":
		return generic
	case raw == "ring_timeout":
		return "missed"
	case raw == "rejected" && localEnd:
		return "rejected" // declined from GOWA
	case raw == "rejected":
		return "rejected_elsewhere" // declined on another device of the account
	case raw == "hangup":
		return "local_hangup"
	case answered:
		return "remote_hangup"
	default:
		return "missed" // the caller gave up before anyone answered
	}
}

// Answer picks up a ringing incoming call. Media flows to the browser connected with
// ConnectBrowser (before or after answering).
func Answer(callID string) (*Snapshot, error) {
	s := Get(callID)
	if s == nil {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return s.Snapshot(), ErrEnded
	}
	if s.direction != "incoming" || !s.acceptedAt.IsZero() {
		s.mu.Unlock()
		return s.Snapshot(), fmt.Errorf("%w: only a ringing incoming call can be answered", ErrState)
	}
	call := s.call
	s.mu.Unlock()
	if err := call.Answer(); err != nil {
		return s.Snapshot(), fmt.Errorf("answer: %w", err)
	}
	s.transition(StateAccepted, func() { s.acceptedAt = time.Now() })
	return s.Snapshot(), nil
}

// Reject declines a ringing incoming call.
func Reject(callID string) (*Snapshot, error) {
	s := Get(callID)
	if s == nil {
		return nil, ErrNotFound
	}
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return s.Snapshot(), ErrEnded
	}
	if s.direction != "incoming" || !s.acceptedAt.IsZero() {
		s.mu.Unlock()
		return s.Snapshot(), fmt.Errorf("%w: only a ringing incoming call can be declined; hang up instead", ErrState)
	}
	s.localEnd = true
	call := s.call
	s.mu.Unlock()
	if err := call.Reject(); err != nil {
		logrus.Warnf("livecall: reject %s: %v", callID, err)
	}
	return s.Snapshot(), nil
}
