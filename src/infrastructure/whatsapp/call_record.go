package whatsapp

import (
	"context"
	"encoding/json"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/livecall"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
)

func init() {
	// call.state events from live calls use the same webhook targets, filters and
	// signing as every other event; their state is kept as a call record in chat storage.
	livecall.SetEventForwarder(forwardPayloadToConfiguredWebhooks)
	livecall.SetRecordStore(func(ctx context.Context, client *whatsmeow.Client, snap *livecall.Snapshot) {
		if dm := GetDeviceManager(); dm != nil {
			StoreOutgoingCallRecord(ctx, dm.GetStorage(), client, snap)
		}
	})
}

// OutgoingCallMessageID is the chat-storage message ID of a call record.
func OutgoingCallMessageID(callID string) string { return "call:" + callID }

// StoreOutgoingCallRecord upserts an outgoing call as a synthetic chat message
// (media_type "call"), the same shape incoming calls use, so GET /call/logs and chat
// history list both directions.
func StoreOutgoingCallRecord(ctx context.Context, repo domainChatStorage.IChatStorageRepository, client *whatsmeow.Client, snap *livecall.Snapshot) {
	if repo == nil || snap == nil || snap.CallID == "" || client == nil || client.Store == nil || client.Store.ID == nil {
		return
	}
	deviceID := client.Store.ID.ToNonAD().String()

	chatJID, err := types.ParseJID(snap.ChatJID)
	if err != nil || chatJID.User == "" {
		logrus.Warnf("livecall: skip call record %s: bad chat jid %q", snap.CallID, snap.ChatJID)
		return
	}
	chatJID = NormalizeJIDFromLID(ctx, chatJID, client).ToNonAD()
	chatJIDStr := chatJID.String()

	existing, err := repo.GetChatByDevice(deviceID, chatJIDStr)
	if err != nil {
		logrus.Warnf("livecall: call record %s: get chat: %v", snap.CallID, err)
		return
	}
	chat := &domainChatStorage.Chat{
		DeviceID:        deviceID,
		JID:             chatJIDStr,
		Name:            repo.GetChatNameWithPushNameByDevice(deviceID, chatJID, chatJIDStr, chatJID.User, ""),
		LastMessageTime: snap.StartedAt,
	}
	if existing != nil {
		chat.EphemeralExpiration = existing.EphemeralExpiration
		chat.Archived = existing.Archived
		if existing.LastMessageTime.After(chat.LastMessageTime) {
			chat.LastMessageTime = existing.LastMessageTime
		}
	}
	if err := StoreChatWithGroupSubject(ctx, repo, chat); err != nil {
		logrus.Warnf("livecall: call record %s: store chat: %v", snap.CallID, err)
		return
	}

	meta := map[string]any{
		"call_id":             snap.CallID,
		"auto_rejected":       false,
		"direction":           "outgoing",
		"video":               snap.Video,
		"state":               snap.State,
		"duration_sec":        snap.DurationSec,
		"ring_sec":            snap.RingSec,
		"recording_available": snap.Recording,
	}
	if snap.Reason != "" {
		meta["reason"] = snap.Reason
	}
	if snap.AcceptedAt != nil {
		meta["accepted_at"] = snap.AcceptedAt.Format(time.RFC3339)
	}
	if snap.EndedAt != nil {
		meta["ended_at"] = snap.EndedAt.Format(time.RFC3339)
	}
	metaBytes, _ := json.Marshal(meta)

	content := "Outgoing call"
	if snap.Video {
		content = "Outgoing video call"
	}
	if err := repo.StoreMessage(&domainChatStorage.Message{
		ID:           OutgoingCallMessageID(snap.CallID),
		ChatJID:      chatJIDStr,
		DeviceID:     deviceID,
		Sender:       deviceID,
		Content:      content,
		Timestamp:    snap.StartedAt,
		IsFromMe:     true,
		MediaType:    "call",
		CallMetadata: string(metaBytes),
	}); err != nil {
		logrus.Warnf("livecall: call record %s: store message: %v", snap.CallID, err)
	}
}
