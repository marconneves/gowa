package chatstorage

import (
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	"github.com/stretchr/testify/require"
)

const (
	labelDeviceA = "628111111111@s.whatsapp.net"
	labelDeviceB = "628222222222@s.whatsapp.net"
)

func labelChatJIDs(t *testing.T, repo *SQLiteRepository, deviceID, labelID string) []string {
	t.Helper()
	associations, err := repo.ListLabelAssociations(deviceID, labelID)
	require.NoError(t, err)
	jids := make([]string, 0, len(associations))
	for _, association := range associations {
		jids = append(jids, association.LabelID+"/"+association.ChatJID)
	}
	return jids
}

func TestLabelUpsertReplacesTheWholeLabel(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{
		DeviceID: labelDeviceA, LabelID: "5", Name: "Paid", Color: 3, Type: "CUSTOM",
		OrderIndex: 2, IsActive: true, PredefinedID: 4,
	}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{
		DeviceID: labelDeviceA, LabelID: "5", Name: "Paid in full", Color: 7, OrderIndex: 1,
	}))

	labels, err := repo.ListLabels(labelDeviceA)
	require.NoError(t, err)
	require.Len(t, labels, 1)
	label := labels[0]
	require.Equal(t, "Paid in full", label.Name)
	require.Equal(t, int32(7), label.Color)
	require.Equal(t, int32(1), label.OrderIndex)
	require.Empty(t, label.Type)
	require.Zero(t, label.PredefinedID)
	require.False(t, label.IsActive)
}

func TestLabelsAreOrderedAndScopedByDevice(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	for _, label := range []*domainChatStorage.Label{
		{DeviceID: labelDeviceA, LabelID: "7", Name: "Second", OrderIndex: 2},
		{DeviceID: labelDeviceA, LabelID: "6", Name: "First", OrderIndex: 1},
		{DeviceID: labelDeviceB, LabelID: "6", Name: "Other device", OrderIndex: 0},
	} {
		require.NoError(t, repo.UpsertLabel(label))
	}

	labels, err := repo.ListLabels(labelDeviceA)
	require.NoError(t, err)
	require.Len(t, labels, 2)
	require.Equal(t, "First", labels[0].Name)
	require.Equal(t, "Second", labels[1].Name)
}

func TestLabelAssociationsFollowTheirLabel(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid"}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "6", Name: "Lead"}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceB, LabelID: "5", Name: "Paid"}))
	for _, association := range []*domainChatStorage.LabelAssociation{
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"},
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "123456789012345@lid"},
		{DeviceID: labelDeviceA, LabelID: "6", ChatJID: "628333333333@s.whatsapp.net"},
		// An association can arrive before its label, or after the label was deleted.
		{DeviceID: labelDeviceA, LabelID: "9", ChatJID: "628444444444@s.whatsapp.net"},
		{DeviceID: labelDeviceB, LabelID: "5", ChatJID: "628555555555@s.whatsapp.net"},
	} {
		require.NoError(t, repo.UpsertLabelAssociation(association))
	}
	require.NoError(t, repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{
		DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net",
	}), "a repeated association is idempotent")

	require.Equal(t, []string{"5/123456789012345@lid", "5/628333333333@s.whatsapp.net", "6/628333333333@s.whatsapp.net"},
		labelChatJIDs(t, repo, labelDeviceA, ""))
	require.Equal(t, []string{"5/123456789012345@lid", "5/628333333333@s.whatsapp.net"}, labelChatJIDs(t, repo, labelDeviceA, "5"))
	require.Empty(t, labelChatJIDs(t, repo, labelDeviceA, "9"), "chats of an unknown label are hidden")

	require.NoError(t, repo.DeleteLabelAssociation(labelDeviceA, "5", "123456789012345@lid"))
	require.Equal(t, []string{"5/628333333333@s.whatsapp.net"}, labelChatJIDs(t, repo, labelDeviceA, "5"))

	require.NoError(t, repo.DeleteLabel(labelDeviceA, "5"))
	labels, err := repo.ListLabels(labelDeviceA)
	require.NoError(t, err)
	require.Len(t, labels, 1)
	require.Equal(t, "6", labels[0].LabelID)
	require.Equal(t, []string{"6/628333333333@s.whatsapp.net"}, labelChatJIDs(t, repo, labelDeviceA, ""))
	require.Equal(t, []string{"5/628555555555@s.whatsapp.net"}, labelChatJIDs(t, repo, labelDeviceB, ""),
		"deleting a label leaves other devices alone")
}

func TestDeleteLabelDataBeforeKeepsRowsWrittenSinceTheCutoff(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid"}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "6", Name: "Gone"}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceB, LabelID: "6", Name: "Other device"}))
	require.NoError(t, repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"}))
	require.NoError(t, repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628444444444@s.whatsapp.net"}))

	time.Sleep(5 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid"}))
	require.NoError(t, repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"}))

	require.NoError(t, repo.DeleteLabelDataBefore(labelDeviceA, cutoff))

	labels, err := repo.ListLabels(labelDeviceA)
	require.NoError(t, err)
	require.Len(t, labels, 1)
	require.Equal(t, "5", labels[0].LabelID)
	require.Equal(t, []string{"5/628333333333@s.whatsapp.net"}, labelChatJIDs(t, repo, labelDeviceA, ""))
	other, err := repo.ListLabels(labelDeviceB)
	require.NoError(t, err)
	require.Len(t, other, 1)
}

func TestDeviceCleanupRemovesLabels(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	for _, deviceID := range []string{labelDeviceA, labelDeviceB} {
		require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: deviceID, LabelID: "5", Name: "Paid"}))
		require.NoError(t, repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: deviceID, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"}))
	}

	require.NoError(t, repo.DeleteDeviceData(labelDeviceA))
	labels, err := repo.ListLabels(labelDeviceA)
	require.NoError(t, err)
	require.Empty(t, labels)
	var orphans int
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM label_chats WHERE device_id = ?`, labelDeviceA).Scan(&orphans))
	require.Zero(t, orphans)
	require.Len(t, labelChatJIDs(t, repo, labelDeviceB, ""), 1)

	require.NoError(t, repo.TruncateAllChats())
	labels, err = repo.ListLabels(labelDeviceB)
	require.NoError(t, err)
	require.Empty(t, labels)
	require.Empty(t, labelChatJIDs(t, repo, labelDeviceB, ""))
}

func labelMessageKeys(t *testing.T, repo *SQLiteRepository, deviceID, labelID string, chats []string, messageID string) []string {
	t.Helper()
	associations, err := repo.ListLabelMessageAssociations(deviceID, labelID, chats, messageID)
	require.NoError(t, err)
	keys := make([]string, 0, len(associations))
	for _, association := range associations {
		keys = append(keys, association.LabelID+"/"+association.ChatJID+"/"+association.MessageID)
	}
	return keys
}

func TestGetLabelReturnsNilWhenUnknown(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid", Color: 3}))

	label, err := repo.GetLabel(labelDeviceA, "5")
	require.NoError(t, err)
	require.NotNil(t, label)
	require.Equal(t, "Paid", label.Name)
	require.Equal(t, int32(3), label.Color)

	label, err = repo.GetLabel(labelDeviceB, "5")
	require.NoError(t, err)
	require.Nil(t, label, "labels are scoped by device")
	label, err = repo.GetLabel(labelDeviceA, "6")
	require.NoError(t, err)
	require.Nil(t, label)
}

func TestListLabelAssociationsByChatMatchesEverySpelling(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid", OrderIndex: 2}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "6", Name: "Lead", OrderIndex: 1}))
	for _, association := range []*domainChatStorage.LabelAssociation{
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"},
		{DeviceID: labelDeviceA, LabelID: "6", ChatJID: "123456789012345@lid"},
		{DeviceID: labelDeviceA, LabelID: "9", ChatJID: "628333333333@s.whatsapp.net"}, // unknown label
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: "628444444444@s.whatsapp.net"},
		{DeviceID: labelDeviceB, LabelID: "5", ChatJID: "628333333333@s.whatsapp.net"},
	} {
		require.NoError(t, repo.UpsertLabelAssociation(association))
	}

	associations, err := repo.ListLabelAssociationsByChat(labelDeviceA, []string{"628333333333@s.whatsapp.net", "123456789012345@lid"})
	require.NoError(t, err)
	got := make([]string, 0, len(associations))
	for _, association := range associations {
		got = append(got, association.LabelID+"/"+association.ChatJID)
	}
	require.Equal(t, []string{"6/123456789012345@lid", "5/628333333333@s.whatsapp.net"}, got, "ordered by label order index")

	associations, err = repo.ListLabelAssociationsByChat(labelDeviceA, nil)
	require.NoError(t, err)
	require.Empty(t, associations)
}

func TestLabelMessageAssociations(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid"}))
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "6", Name: "Lead"}))
	chat := "628333333333@s.whatsapp.net"
	for _, association := range []*domainChatStorage.LabelMessageAssociation{
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: chat, MessageID: "M1"},
		{DeviceID: labelDeviceA, LabelID: "5", ChatJID: chat, MessageID: "M2"},
		{DeviceID: labelDeviceA, LabelID: "6", ChatJID: chat, MessageID: "M1"},
		{DeviceID: labelDeviceA, LabelID: "6", ChatJID: "120363000000000042@g.us", MessageID: "G1"},
		{DeviceID: labelDeviceA, LabelID: "9", ChatJID: chat, MessageID: "M1"}, // unknown label
		{DeviceID: labelDeviceB, LabelID: "5", ChatJID: chat, MessageID: "M1"},
	} {
		require.NoError(t, repo.UpsertLabelMessageAssociation(association))
	}
	require.NoError(t, repo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{
		DeviceID: labelDeviceA, LabelID: "5", ChatJID: chat, MessageID: "M1",
	}), "a repeated association is idempotent")
	require.Error(t, repo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{DeviceID: labelDeviceA, LabelID: "5", ChatJID: chat}))

	require.Equal(t, []string{"5/" + chat + "/M1", "5/" + chat + "/M2"}, labelMessageKeys(t, repo, labelDeviceA, "5", nil, ""))
	require.Equal(t, []string{"5/" + chat + "/M1", "6/" + chat + "/M1"}, labelMessageKeys(t, repo, labelDeviceA, "", []string{chat}, "M1"))
	require.Equal(t, []string{"6/120363000000000042@g.us/G1"}, labelMessageKeys(t, repo, labelDeviceA, "6", []string{"120363000000000042@g.us"}, ""))

	require.NoError(t, repo.DeleteLabelMessageAssociation(labelDeviceA, "5", chat, "M2"))
	require.Equal(t, []string{"5/" + chat + "/M1"}, labelMessageKeys(t, repo, labelDeviceA, "5", nil, ""))

	require.NoError(t, repo.DeleteLabel(labelDeviceA, "5"))
	var rows int
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM label_messages WHERE device_id = ? AND label_id = '5'`, labelDeviceA).Scan(&rows))
	require.Zero(t, rows, "deleting a label removes its message associations")
	require.Len(t, labelMessageKeys(t, repo, labelDeviceA, "6", nil, ""), 2)
}

func TestLabelSyncState(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	syncedAt, err := repo.GetLabelSyncedAt(labelDeviceA)
	require.NoError(t, err)
	require.True(t, syncedAt.IsZero())

	now := time.Now().UTC().Truncate(time.Second)
	require.NoError(t, repo.SetLabelSyncedAt(labelDeviceA, now))
	require.NoError(t, repo.SetLabelSyncedAt(labelDeviceA, now.Add(time.Minute)))
	syncedAt, err = repo.GetLabelSyncedAt(labelDeviceA)
	require.NoError(t, err)
	require.True(t, syncedAt.Equal(now.Add(time.Minute)), "got %s", syncedAt)
	require.Error(t, repo.SetLabelSyncedAt(" ", now))

	other, err := repo.GetLabelSyncedAt(labelDeviceB)
	require.NoError(t, err)
	require.True(t, other.IsZero())
}

func TestLabelMessageCleanup(t *testing.T) {
	repo := newTestSQLiteRepository(t)
	chat := "628333333333@s.whatsapp.net"
	for _, deviceID := range []string{labelDeviceA, labelDeviceB} {
		require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: deviceID, LabelID: "5", Name: "Paid"}))
		require.NoError(t, repo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{DeviceID: deviceID, LabelID: "5", ChatJID: chat, MessageID: "OLD"}))
		require.NoError(t, repo.SetLabelSyncedAt(deviceID, time.Now()))
	}

	// A resync prunes message labels it did not rewrite.
	time.Sleep(5 * time.Millisecond)
	cutoff := time.Now()
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelDeviceA, LabelID: "5", Name: "Paid"}))
	require.NoError(t, repo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{DeviceID: labelDeviceA, LabelID: "5", ChatJID: chat, MessageID: "NEW"}))
	require.NoError(t, repo.DeleteLabelDataBefore(labelDeviceA, cutoff))
	require.Equal(t, []string{"5/" + chat + "/NEW"}, labelMessageKeys(t, repo, labelDeviceA, "", nil, ""))

	require.NoError(t, repo.DeleteDeviceData(labelDeviceA))
	var rows int
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM label_messages WHERE device_id = ?`, labelDeviceA).Scan(&rows))
	require.Zero(t, rows)
	syncedAt, err := repo.GetLabelSyncedAt(labelDeviceA)
	require.NoError(t, err)
	require.True(t, syncedAt.IsZero(), "a removed device syncs its labels again after pairing")
	require.Len(t, labelMessageKeys(t, repo, labelDeviceB, "", nil, ""), 1)

	require.NoError(t, repo.TruncateAllChats())
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM label_messages`).Scan(&rows))
	require.Zero(t, rows)
	require.NoError(t, repo.db.QueryRow(`SELECT COUNT(*) FROM label_sync_state`).Scan(&rows))
	require.Zero(t, rows)
}
