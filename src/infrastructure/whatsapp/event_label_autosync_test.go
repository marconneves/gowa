package whatsapp

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/config"
	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	waLog "go.mau.fi/whatsmeow/util/log"
	"google.golang.org/protobuf/proto"
)

// fakeLabelRepo keeps labels and the sync marker in memory; this package's
// tests cannot import the SQLite repository (it imports this package).
type fakeLabelRepo struct {
	domainChatStorage.IChatStorageRepository
	mu       sync.Mutex
	labels   map[string]*domainChatStorage.Label
	syncedAt map[string]time.Time
}

func (r *fakeLabelRepo) GetLabel(deviceID, labelID string) (*domainChatStorage.Label, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.labels[deviceID+"/"+labelID], nil
}

func (r *fakeLabelRepo) UpsertLabel(label *domainChatStorage.Label) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.labels[label.DeviceID+"/"+label.LabelID] = label
	return nil
}

func (r *fakeLabelRepo) GetLabelSyncedAt(deviceID string) (time.Time, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.syncedAt[deviceID], nil
}

func (r *fakeLabelRepo) SetLabelSyncedAt(deviceID string, syncedAt time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.syncedAt[deviceID] = syncedAt
	return nil
}

func (r *fakeLabelRepo) GetDeviceRecordByJID(string) (*domainChatStorage.DeviceRecord, error) {
	return nil, nil
}

func newLabelTestRepo(t *testing.T) *fakeLabelRepo {
	t.Helper()
	return &fakeLabelRepo{labels: map[string]*domainChatStorage.Label{}, syncedAt: map[string]time.Time{}}
}

func newLabelTestClient() *whatsmeow.Client {
	account := types.NewADJID("628111111111", 0, 7)
	return whatsmeow.NewClient(&store.Device{ID: &account}, nil)
}

// stubAutoSync replaces the resync and login check for one test.
func stubAutoSync(t *testing.T, resync func(context.Context, *whatsmeow.Client, domainChatStorage.IChatStorageRepository) error) {
	t.Helper()
	oldResync, oldLoggedIn, oldEnabled := resyncLabelsFn, labelClientLoggedIn, config.WhatsappLabelAutoSync
	resyncLabelsFn = resync
	labelClientLoggedIn = func(*whatsmeow.Client) bool { return true }
	config.WhatsappLabelAutoSync = true
	t.Cleanup(func() {
		resyncLabelsFn, labelClientLoggedIn, config.WhatsappLabelAutoSync = oldResync, oldLoggedIn, oldEnabled
	})
}

func waitForAutoSync(t *testing.T, deviceID string) {
	t.Helper()
	require.Eventually(t, func() bool {
		_, running := labelAutoSyncInFlight.Load(deviceID)
		return !running
	}, 2*time.Second, 5*time.Millisecond)
}

func TestAutoSyncLabelsRunsOnceUntilMarked(t *testing.T) {
	repo := newLabelTestRepo(t)
	client := newLabelTestClient()
	const deviceID = "628111111111@s.whatsapp.net"
	var calls atomic.Int32
	stubAutoSync(t, func(_ context.Context, _ *whatsmeow.Client, r domainChatStorage.IChatStorageRepository) error {
		calls.Add(1)
		return r.SetLabelSyncedAt(deviceID, time.Now())
	})

	maybeAutoSyncLabels(context.Background(), client, repo, 0)
	waitForAutoSync(t, deviceID)
	require.Equal(t, int32(1), calls.Load())

	// Synced once: later connections and full syncs do not fetch again.
	maybeAutoSyncLabels(context.Background(), client, repo, 0)
	waitForAutoSync(t, deviceID)
	require.Equal(t, int32(1), calls.Load())
}

func TestAutoSyncLabelsIsSkippedWhenDisabledOrResyncing(t *testing.T) {
	repo := newLabelTestRepo(t)
	client := newLabelTestClient()
	const deviceID = "628111111111@s.whatsapp.net"
	var calls atomic.Int32
	stubAutoSync(t, func(context.Context, *whatsmeow.Client, domainChatStorage.IChatStorageRepository) error {
		calls.Add(1)
		return nil
	})

	config.WhatsappLabelAutoSync = false
	maybeAutoSyncLabels(context.Background(), client, repo, 0)
	waitForAutoSync(t, deviceID)
	require.Zero(t, calls.Load())

	// The AppStateSyncComplete that a resync itself emits must not start another.
	config.WhatsappLabelAutoSync = true
	labelResyncing.Store(client, struct{}{})
	t.Cleanup(func() { labelResyncing.Delete(client) })
	maybeAutoSyncLabels(context.Background(), client, repo, 0)
	waitForAutoSync(t, deviceID)
	require.Zero(t, calls.Load())
}

// A resync rewrites the label store from every label the account has; those
// replayed events must not reach webhooks.
func TestLabelEventsDuringResyncAreStoredWithoutWebhook(t *testing.T) {
	if log == nil {
		log = waLog.Noop
	}
	repo := newLabelTestRepo(t)
	client := newLabelTestClient()

	originalWebhooks, originalEvents := config.WhatsappWebhook, config.WhatsappWebhookEvents
	config.WhatsappWebhook = []string{"https://hooks.example.com/labels"}
	config.WhatsappWebhookEvents = nil
	t.Cleanup(func() { config.WhatsappWebhook, config.WhatsappWebhookEvents = originalWebhooks, originalEvents })
	originalStorage, originalSubmit := webhookStorageForTest, submitWebhookFn
	webhookStorageForTest = repo.GetDeviceRecordByJID
	var forwarded atomic.Int32
	submitWebhookFn = func(context.Context, map[string]any, string, *domainChatStorage.DeviceWebhookConfig) error {
		forwarded.Add(1)
		return nil
	}
	t.Cleanup(func() { webhookStorageForTest, submitWebhookFn = originalStorage, originalSubmit })

	evt := &events.AppState{
		Index:           []string{"label_edit", "5"},
		SyncActionValue: &waSyncAction.SyncActionValue{LabelEditAction: &waSyncAction.LabelEditAction{Name: proto.String("Paid")}},
	}

	labelResyncing.Store(client, struct{}{})
	handleAppState(context.Background(), evt, repo, "628111111111@s.whatsapp.net", client)
	labelResyncing.Delete(client)

	label, err := repo.GetLabel("628111111111@s.whatsapp.net", "5")
	require.NoError(t, err)
	require.NotNil(t, label, "the resync still stores the label")
	time.Sleep(100 * time.Millisecond)
	require.Zero(t, forwarded.Load())

	handleAppState(context.Background(), evt, repo, "628111111111@s.whatsapp.net", client)
	require.Eventually(t, func() bool { return forwarded.Load() == 1 }, 2*time.Second, 10*time.Millisecond,
		"outside a resync the event is forwarded")
}
