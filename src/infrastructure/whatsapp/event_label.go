package whatsapp

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
)

const (
	eventTypeLabelEdit        = "label.edit"
	eventTypeLabelAssociation = "label.association"

	labelAssociationChat    = "chat"
	labelAssociationMessage = "message"
)

func isLabelAppState(evt *events.AppState) bool {
	if evt == nil || len(evt.Index) == 0 {
		return false
	}

	switch evt.Index[0] {
	case appstate.IndexLabelEdit, appstate.IndexLabelAssociationChat, appstate.IndexLabelAssociationMessage:
		return true
	default:
		return false
	}
}

// labelDeviceID is the storage identity of the account a client is logged in as.
func labelDeviceID(client *whatsmeow.Client) string {
	if client == nil || client.Store == nil || client.Store.ID == nil {
		return ""
	}
	return client.Store.ID.ToNonAD().String()
}

// storedLabelForEvent returns the stored label an app state event refers to,
// read before the event is applied, so a deleted label still has a name in its
// webhook. It is nil when the label is unknown or storage is unavailable.
func storedLabelForEvent(evt *events.AppState, chatStorageRepo domainChatStorage.IChatStorageRepository, client *whatsmeow.Client) *domainChatStorage.Label {
	if evt == nil || len(evt.Index) < 2 || chatStorageRepo == nil {
		return nil
	}
	deviceID := labelDeviceID(client)
	if deviceID == "" {
		return nil
	}
	label, err := chatStorageRepo.GetLabel(deviceID, evt.Index[1])
	if err != nil {
		logrus.WithError(err).WithField("label_id", evt.Index[1]).Debug("Failed to read stored label for webhook")
		return nil
	}
	return label
}

func forwardLabelAppStateToWebhook(ctx context.Context, evt *events.AppState, deviceID string, client *whatsmeow.Client, stored *domainChatStorage.Label) error {
	eventName, payload := buildLabelAppStatePayload(ctx, evt, client, stored)
	if eventName == "" {
		return nil
	}

	body := map[string]any{
		"event":     eventName,
		"timestamp": labelAppStateTimestamp(evt),
		"payload":   payload,
	}
	if deviceID != "" {
		body["device_id"] = deviceID
	}

	return forwardPayloadToConfiguredWebhooks(ctx, body, eventName)
}

// buildLabelAppStatePayload maps a label app state mutation to its webhook
// event. stored is the label as stored before the mutation (nil if unknown);
// it gives association events the label's name and color.
func buildLabelAppStatePayload(ctx context.Context, evt *events.AppState, client *whatsmeow.Client, stored *domainChatStorage.Label) (string, map[string]any) {
	if evt == nil || evt.SyncActionValue == nil || len(evt.Index) == 0 {
		return "", nil
	}

	switch evt.Index[0] {
	case appstate.IndexLabelEdit:
		if len(evt.Index) < 2 || evt.LabelEditAction == nil {
			return "", nil
		}

		payload := map[string]any{"label_id": evt.Index[1]}
		addLabelEditActionFields(payload, evt.LabelEditAction)
		// A delete may carry no name; report the one the label had.
		if _, ok := payload["name"]; !ok && stored != nil {
			payload["name"] = stored.Name
		}
		if _, ok := payload["color"]; !ok && stored != nil {
			payload["color"] = stored.Color
		}

		return eventTypeLabelEdit, payload
	case appstate.IndexLabelAssociationChat:
		if len(evt.Index) < 3 || evt.LabelAssociationAction == nil {
			return "", nil
		}

		payload := map[string]any{
			"label_id":         evt.Index[1],
			"labeled":          evt.LabelAssociationAction.GetLabeled(),
			"association_type": labelAssociationChat,
		}
		addStoredLabelFields(payload, stored)
		addLabelChatFields(ctx, client, payload, evt.Index[2])

		return eventTypeLabelAssociation, payload
	case appstate.IndexLabelAssociationMessage:
		// Index: label_message, label ID, chat JID, message ID, from me ("1"/"0"), participant.
		if len(evt.Index) < 4 || evt.LabelAssociationAction == nil {
			return "", nil
		}

		payload := map[string]any{
			"label_id":         evt.Index[1],
			"labeled":          evt.LabelAssociationAction.GetLabeled(),
			"association_type": labelAssociationMessage,
			"message_id":       evt.Index[3],
		}
		if len(evt.Index) > 4 {
			payload["is_from_me"] = evt.Index[4] == "1"
		}
		addStoredLabelFields(payload, stored)
		addLabelChatFields(ctx, client, payload, evt.Index[2])

		return eventTypeLabelAssociation, payload
	default:
		return "", nil
	}
}

func addStoredLabelFields(payload map[string]any, stored *domainChatStorage.Label) {
	if stored == nil {
		return
	}
	payload["label_name"] = stored.Name
	payload["label_color"] = stored.Color
}

func addLabelEditActionFields(payload map[string]any, action *waSyncAction.LabelEditAction) {
	if action.Name != nil {
		payload["name"] = action.GetName()
	}
	if action.Color != nil {
		payload["color"] = action.GetColor()
	}
	if action.PredefinedID != nil {
		payload["predefined_id"] = action.GetPredefinedID()
	}
	if action.Deleted != nil {
		payload["deleted"] = action.GetDeleted()
	}
	if action.OrderIndex != nil {
		payload["order_index"] = action.GetOrderIndex()
	}
	if action.IsActive != nil {
		payload["is_active"] = action.GetIsActive()
	}
	if action.Type != nil {
		payload["type"] = action.GetType().String()
	}
	if action.IsImmutable != nil {
		payload["is_immutable"] = action.GetIsImmutable()
	}
	if action.MuteEndTimeMS != nil {
		payload["mute_end_time_ms"] = action.GetMuteEndTimeMS()
	}
}

func addLabelChatFields(ctx context.Context, client *whatsmeow.Client, payload map[string]any, rawJID string) {
	jid, err := types.ParseJID(rawJID)
	if err != nil {
		payload["chat_id"] = rawJID

		return
	}

	chatJID := jid.ToNonAD()
	if chatJID.Server == "lid" {
		payload["chat_lid"] = chatJID.String()
		if client != nil {
			chatJID = NormalizeJIDFromLID(ctx, chatJID, client).ToNonAD()
		}
	}

	payload["chat_id"] = chatJID.String()
}

func labelAppStateTimestamp(evt *events.AppState) string {
	if ts := evt.GetTimestamp(); ts > 0 {
		return time.UnixMilli(ts).UTC().Format(time.RFC3339)
	}

	return time.Now().UTC().Format(time.RFC3339)
}

// normalizeLabelIndexJID drops the device part of an app state index JID and
// keeps an unparsable value as is, so a later unlabel of the same index finds
// the stored row.
func normalizeLabelIndexJID(raw string) string {
	if jid, err := types.ParseJID(raw); err == nil {
		return jid.ToNonAD().String()
	}
	return raw
}

// storeLabelAppState applies a label_edit, label_jid or label_message
// mutation to the label store of the device whose client received it. Chats
// keep the JID of the app state index, so a later unlabel of the same index
// finds the row; readers resolve LIDs to phone JIDs.
func storeLabelAppState(evt *events.AppState, chatStorageRepo domainChatStorage.IChatStorageRepository, client *whatsmeow.Client) error {
	if evt == nil || evt.SyncActionValue == nil || len(evt.Index) < 2 || chatStorageRepo == nil {
		return nil
	}
	deviceID := labelDeviceID(client)
	if deviceID == "" {
		return nil
	}
	labelID := evt.Index[1]

	switch evt.Index[0] {
	case appstate.IndexLabelEdit:
		action := evt.LabelEditAction
		if action == nil {
			return nil
		}
		if action.GetDeleted() {
			return chatStorageRepo.DeleteLabel(deviceID, labelID)
		}
		return chatStorageRepo.UpsertLabel(LabelFromEditAction(deviceID, labelID, action))
	case appstate.IndexLabelAssociationChat:
		if len(evt.Index) < 3 || evt.LabelAssociationAction == nil {
			return nil
		}
		chatJID := normalizeLabelIndexJID(evt.Index[2])
		if !evt.LabelAssociationAction.GetLabeled() {
			return chatStorageRepo.DeleteLabelAssociation(deviceID, labelID, chatJID)
		}
		return chatStorageRepo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{
			DeviceID: deviceID,
			LabelID:  labelID,
			ChatJID:  chatJID,
		})
	case appstate.IndexLabelAssociationMessage:
		if len(evt.Index) < 4 || evt.LabelAssociationAction == nil {
			return nil
		}
		chatJID := normalizeLabelIndexJID(evt.Index[2])
		messageID := evt.Index[3]
		if !evt.LabelAssociationAction.GetLabeled() {
			return chatStorageRepo.DeleteLabelMessageAssociation(deviceID, labelID, chatJID, messageID)
		}
		return chatStorageRepo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{
			DeviceID:  deviceID,
			LabelID:   labelID,
			ChatJID:   chatJID,
			MessageID: messageID,
		})
	default:
		return nil
	}
}

// LabelFromEditAction converts a label_edit value into the stored label.
func LabelFromEditAction(deviceID, labelID string, action *waSyncAction.LabelEditAction) *domainChatStorage.Label {
	label := &domainChatStorage.Label{
		DeviceID:     deviceID,
		LabelID:      labelID,
		Name:         action.GetName(),
		Color:        action.GetColor(),
		PredefinedID: action.GetPredefinedID(),
		OrderIndex:   action.GetOrderIndex(),
		IsActive:     action.GetIsActive(),
		IsImmutable:  action.GetIsImmutable(),
	}
	if action.Type != nil {
		label.Type = action.GetType().String()
	}
	return label
}

var labelResyncMu sync.Mutex

// labelStoreFailures counts label mutations that could not be stored, for
// every device. A resync compares it around the fetch.
var labelStoreFailures atomic.Int64

// labelResyncing holds the clients whose labels are being rebuilt by a full
// fetch. Their label events rewrite the store but are not sent to webhooks:
// a resync replays every label and association the account has.
var labelResyncing sync.Map

func isLabelResyncing(client *whatsmeow.Client) bool {
	if client == nil {
		return false
	}
	_, ok := labelResyncing.Load(client)
	return ok
}

// ErrLabelStoreIncomplete means a resync fetched the labels but at least one
// of them was not stored, so the store must not be pruned against it.
var ErrLabelStoreIncomplete = errors.New("label store was not fully rebuilt")

// FetchLabelAppState re-downloads the regular app state patch, which carries
// label_edit, label_jid and label_message, and dispatches every mutation in it
// as an event, so the label store is rebuilt through the normal event path
// before it returns.
//
// whatsmeow drops the events of a full sync unless EmitAppStateEventsOnFullSync
// is set, so the flag is set for this call only. whatsmeow reads it only for
// full syncs and app state recovery, never for the incremental syncs that
// run after pairing.
func FetchLabelAppState(ctx context.Context, client *whatsmeow.Client) error {
	if client == nil {
		return pkgError.ErrWaCLI
	}
	labelResyncMu.Lock()
	defer labelResyncMu.Unlock()

	previous := client.EmitAppStateEventsOnFullSync
	client.EmitAppStateEventsOnFullSync = true
	labelResyncing.Store(client, struct{}{})
	defer func() {
		labelResyncing.Delete(client)
		client.EmitAppStateEventsOnFullSync = previous
	}()

	return fetchLabelAppState(func() error {
		return client.FetchAppState(ctx, appstate.WAPatchRegular, true, false)
	})
}

// fetchLabelAppState runs a label fetch and fails when a label mutation could
// not be stored while it ran. The counter is shared by all devices, so a
// failure on another device at the same moment also fails this sync; the
// caller then keeps its rows and the sync can be repeated.
func fetchLabelAppState(fetch func() error) error {
	failuresBefore := labelStoreFailures.Load()
	if err := fetch(); err != nil {
		return err
	}
	if labelStoreFailures.Load() != failuresBefore {
		return ErrLabelStoreIncomplete
	}
	return nil
}

// ResyncLabels rebuilds the device's label store from a full fetch of the
// app state that carries labels, removes the labels and associations the
// fetch no longer contains, and records when it ran.
func ResyncLabels(ctx context.Context, client *whatsmeow.Client, chatStorageRepo domainChatStorage.IChatStorageRepository) error {
	if client == nil {
		return pkgError.ErrWaCLI
	}
	deviceID := labelDeviceID(client)
	if deviceID == "" {
		return pkgError.ErrNotLoggedIn
	}
	if chatStorageRepo == nil {
		return errors.New("label resync requires chat storage")
	}
	startedAt := time.Now()
	if err := FetchLabelAppState(ctx, client); err != nil {
		return err
	}
	if err := chatStorageRepo.DeleteLabelDataBefore(deviceID, startedAt); err != nil {
		return err
	}
	return chatStorageRepo.SetLabelSyncedAt(deviceID, time.Now())
}

// labelAutoSyncInFlight holds the device IDs with an automatic label sync
// running, so the Connected and AppStateSyncComplete triggers start one sync.
var labelAutoSyncInFlight sync.Map

// labelAutoSyncDelay leaves time after a connection for whatsmeow's own
// initial app state sync, which brings the keys a fetch needs.
var labelAutoSyncDelay = 15 * time.Second

// resyncLabelsFn and labelClientLoggedIn are replaced in tests.
var (
	resyncLabelsFn      = ResyncLabels
	labelClientLoggedIn = func(client *whatsmeow.Client) bool { return client.IsLoggedIn() }
)

// maybeAutoSyncLabels starts a background label resync for a device whose
// labels were never rebuilt by a full fetch: after pairing, whatsmeow applies
// the initial app state without emitting events, so the labels that already
// existed would otherwise never be stored. It runs once per device; later
// changes arrive as incremental events. WHATSAPP_LABEL_AUTO_SYNC=false
// disables it, leaving POST /user/my/labels/sync.
func maybeAutoSyncLabels(ctx context.Context, client *whatsmeow.Client, chatStorageRepo domainChatStorage.IChatStorageRepository, delay time.Duration) {
	if !config.WhatsappLabelAutoSync || client == nil || chatStorageRepo == nil || isLabelResyncing(client) {
		return
	}
	deviceID := labelDeviceID(client)
	if deviceID == "" {
		return
	}
	if _, running := labelAutoSyncInFlight.LoadOrStore(deviceID, struct{}{}); running {
		return
	}
	go func() {
		defer labelAutoSyncInFlight.Delete(deviceID)
		defer func() {
			// A background sync must never take the process down.
			if r := recover(); r != nil {
				logrus.WithField("device_id", deviceID).Errorf("Automatic label sync panicked: %v", r)
			}
		}()
		if delay > 0 {
			select {
			case <-time.After(delay):
			case <-ctx.Done():
				return
			}
		}
		if !labelClientLoggedIn(client) {
			return
		}
		syncedAt, err := chatStorageRepo.GetLabelSyncedAt(deviceID)
		if err != nil {
			logrus.WithError(err).WithField("device_id", deviceID).Warn("Failed to read label sync state")
			return
		}
		if !syncedAt.IsZero() {
			return
		}
		syncCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		if err := resyncLabelsFn(syncCtx, client, chatStorageRepo); err != nil {
			logrus.WithError(err).WithField("device_id", deviceID).Warn("Automatic label sync failed; it is retried on the next connection, or run POST /user/my/labels/sync")
			return
		}
		logrus.WithField("device_id", deviceID).Info("Labels synced from WhatsApp app state")
	}()
}
