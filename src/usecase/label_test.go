package usecase

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/chatstorage"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/sqlite"
	"github.com/stretchr/testify/require"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

const labelOwner = "628111111111@s.whatsapp.net"

// labelLIDMap maps LIDs and phone JIDs both ways.
type labelLIDMap map[types.JID]types.JID

func (m labelLIDMap) GetPNForLID(_ context.Context, lid types.JID) (types.JID, error) {
	if pn, ok := m[lid]; ok {
		return pn, nil
	}
	return types.EmptyJID, errors.New("no mapping")
}

func (m labelLIDMap) GetLIDForPN(_ context.Context, pn types.JID) (types.JID, error) {
	for lid, mapped := range m {
		if mapped == pn {
			return lid, nil
		}
	}
	return types.EmptyJID, errors.New("no mapping")
}

type labelTestEnv struct {
	service    serviceLabel
	repo       domainChatStorage.IChatStorageRepository
	client     *labelClient
	patches    []appstate.PatchInfo
	isBusiness bool
	sendErr    error
}

var (
	testLID   = types.NewJID("123456789012345", types.HiddenUserServer)
	testPhone = types.NewJID("628333333333", types.DefaultUserServer)
)

func newLabelTestEnv(t *testing.T) *labelTestEnv {
	t.Helper()
	db, err := sql.Open(sqlite.DriverName, ":memory:")
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	repo := chatstorage.NewStorageRepository(db)
	require.NoError(t, repo.InitializeSchema())

	env := &labelTestEnv{
		repo:       repo,
		isBusiness: true,
		client: &labelClient{
			deviceID: labelOwner,
			ownJID:   types.NewJID("628111111111", types.DefaultUserServer),
			lids:     labelLIDMap{testLID: testPhone},
		},
	}
	env.service = serviceLabel{
		chatStorageRepo: repo,
		resolveClientFn: func(context.Context) (*labelClient, error) { return env.client, nil },
		sendAppStateFn: func(_ context.Context, _ *labelClient, patch appstate.PatchInfo) error {
			if env.sendErr != nil {
				return env.sendErr
			}
			env.patches = append(env.patches, patch)
			return nil
		},
		isBusinessFn: func(context.Context, *labelClient) (bool, error) { return env.isBusiness, nil },
	}
	return env
}

func (env *labelTestEnv) lastIndex(t *testing.T) []string {
	t.Helper()
	require.NotEmpty(t, env.patches)
	patch := env.patches[len(env.patches)-1]
	require.Equal(t, appstate.WAPatchRegular, patch.Type)
	require.Len(t, patch.Mutations, 1)
	require.Equal(t, int32(3), patch.Mutations[0].Version)
	return patch.Mutations[0].Index
}

func labelColor(value int32) *int32 { return &value }

func TestCreateLabelPicksTheNextIDAndOrder(t *testing.T) {
	env := newLabelTestEnv(t)
	ctx := context.Background()
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid", OrderIndex: 4}))
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "12", Name: "Lead", OrderIndex: 2}))

	label, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: "  VIP  ", Color: labelColor(7)})
	require.NoError(t, err)
	require.Equal(t, domainLabel.Label{LabelID: "13", Name: "VIP", Color: 7, OrderIndex: 5}, label)
	require.Equal(t, []string{"label_edit", "13"}, env.lastIndex(t))
	action := env.patches[0].Mutations[0].Value.GetLabelEditAction()
	require.Equal(t, "VIP", action.GetName())
	require.Equal(t, int32(7), action.GetColor())
	require.False(t, action.GetDeleted())

	stored, err := env.repo.GetLabel(labelOwner, "13")
	require.NoError(t, err)
	require.NotNil(t, stored, "the label is usable before the resync event arrives")
}

func TestLabelWritesValidateInput(t *testing.T) {
	env := newLabelTestEnv(t)
	ctx := context.Background()
	var validation pkgError.ValidationError
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"color above range", func() error {
			_, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: "VIP", Color: labelColor(20)})
			return err
		}},
		{"negative color", func() error {
			_, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: "VIP", Color: labelColor(-1)})
			return err
		}},
		{"missing color", func() error {
			_, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: "VIP"})
			return err
		}},
		{"blank name", func() error {
			_, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: " ", Color: labelColor(1)})
			return err
		}},
		{"update without fields", func() error {
			_, err := env.service.UpdateLabel(ctx, domainLabel.UpdateLabelRequest{LabelID: "5"})
			return err
		}},
		{"update color out of range", func() error {
			_, err := env.service.UpdateLabel(ctx, domainLabel.UpdateLabelRequest{LabelID: "5", Color: labelColor(99)})
			return err
		}},
		{"chat label without labeled", func() error {
			_, err := env.service.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: testPhone.String(), LabelID: "5"})
			return err
		}},
		{"message label without phone", func() error {
			_, err := env.service.LabelMessage(ctx, domainLabel.MessageLabelRequest{MessageID: "X", LabelID: "5", Labeled: proto.Bool(true)})
			return err
		}},
	} {
		err := tc.call()
		require.ErrorAs(t, err, &validation, tc.name)
	}
	require.Empty(t, env.patches, "invalid requests send nothing")
}

func TestLabelWritesRequireABusinessAccount(t *testing.T) {
	env := newLabelTestEnv(t)
	env.isBusiness = false
	ctx := context.Background()
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid"}))

	_, err := env.service.CreateLabel(ctx, domainLabel.CreateLabelRequest{Name: "VIP", Color: labelColor(1)})
	require.ErrorIs(t, err, pkgError.ErrNotBusinessAccount)
	require.Equal(t, 403, pkgError.ErrNotBusinessAccount.StatusCode())
	_, err = env.service.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: testPhone.String(), LabelID: "5", Labeled: proto.Bool(true)})
	require.ErrorIs(t, err, pkgError.ErrNotBusinessAccount)
	require.Empty(t, env.patches)

	// Reads stay available: consumer accounts also have chat lists.
	response, err := env.service.ChatLabels(ctx, domainLabel.ChatLabelsRequest{ChatJID: testPhone.String()})
	require.NoError(t, err)
	require.Empty(t, response.Data)
}

func TestUnknownLabelIsNotFound(t *testing.T) {
	env := newLabelTestEnv(t)
	ctx := context.Background()
	_, err := env.service.UpdateLabel(ctx, domainLabel.UpdateLabelRequest{LabelID: "77", Name: proto.String("X")})
	require.ErrorIs(t, err, pkgError.ErrLabelNotFound)
	_, err = env.service.DeleteLabel(ctx, domainLabel.DeleteLabelRequest{LabelID: "77"})
	require.ErrorIs(t, err, pkgError.ErrLabelNotFound)
	_, err = env.service.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: testPhone.String(), LabelID: "77", Labeled: proto.Bool(true)})
	require.ErrorIs(t, err, pkgError.ErrLabelNotFound)
	_, err = env.service.LabelMessage(ctx, domainLabel.MessageLabelRequest{MessageID: "X", Phone: testPhone.String(), LabelID: "77", Labeled: proto.Bool(true)})
	require.ErrorIs(t, err, pkgError.ErrLabelNotFound)
	_, err = env.service.LabelMessages(ctx, domainLabel.LabelMessagesRequest{LabelID: "77"})
	require.ErrorIs(t, err, pkgError.ErrLabelNotFound)
	require.Equal(t, 404, pkgError.ErrLabelNotFound.StatusCode())
	require.Empty(t, env.patches)
}

func TestUpdateLabelKeepsUnchangedFields(t *testing.T) {
	env := newLabelTestEnv(t)
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{
		DeviceID: labelOwner, LabelID: "1", Name: "New customer", Color: 1, PredefinedID: 1,
		OrderIndex: 3, IsActive: true, Type: "PREDEFINED",
	}))

	label, err := env.service.UpdateLabel(context.Background(), domainLabel.UpdateLabelRequest{LabelID: "1", Color: labelColor(9)})
	require.NoError(t, err)
	require.Equal(t, "New customer", label.Name)
	require.Equal(t, int32(9), label.Color)

	action := env.patches[0].Mutations[0].Value.GetLabelEditAction()
	require.Equal(t, "New customer", action.GetName())
	require.Equal(t, int32(9), action.GetColor())
	require.Equal(t, int32(1), action.GetPredefinedID())
	require.Equal(t, int32(3), action.GetOrderIndex())
	require.True(t, action.GetIsActive())
	require.Equal(t, "PREDEFINED", action.GetType().String())

	stored, err := env.repo.GetLabel(labelOwner, "1")
	require.NoError(t, err)
	require.Equal(t, int32(9), stored.Color)
}

func TestImmutableLabelsCannotBeChanged(t *testing.T) {
	env := newLabelTestEnv(t)
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "2", Name: "Unread", IsImmutable: true}))
	var validation pkgError.ValidationError
	_, err := env.service.UpdateLabel(context.Background(), domainLabel.UpdateLabelRequest{LabelID: "2", Name: proto.String("X")})
	require.ErrorAs(t, err, &validation)
	_, err = env.service.DeleteLabel(context.Background(), domainLabel.DeleteLabelRequest{LabelID: "2"})
	require.ErrorAs(t, err, &validation)
	require.Empty(t, env.patches)
}

func TestDeleteLabelSendsDeletedAndDropsTheStore(t *testing.T) {
	env := newLabelTestEnv(t)
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid", Color: 2}))
	require.NoError(t, env.repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelOwner, LabelID: "5", ChatJID: testPhone.String()}))

	response, err := env.service.DeleteLabel(context.Background(), domainLabel.DeleteLabelRequest{LabelID: "5"})
	require.NoError(t, err)
	require.Equal(t, domainLabel.DeleteLabelResponse{LabelID: "5", Deleted: true}, response)
	require.Equal(t, []string{"label_edit", "5"}, env.lastIndex(t))
	action := env.patches[0].Mutations[0].Value.GetLabelEditAction()
	require.True(t, action.GetDeleted())
	require.Equal(t, "Paid", action.GetName())

	stored, err := env.repo.GetLabel(labelOwner, "5")
	require.NoError(t, err)
	require.Nil(t, stored)
}

func TestSendFailureLeavesTheStoreUnchanged(t *testing.T) {
	env := newLabelTestEnv(t)
	env.sendErr = errors.New("app state conflict")
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid"}))

	_, err := env.service.UpdateLabel(context.Background(), domainLabel.UpdateLabelRequest{LabelID: "5", Name: proto.String("Renamed")})
	require.ErrorContains(t, err, "app state conflict")
	stored, err := env.repo.GetLabel(labelOwner, "5")
	require.NoError(t, err)
	require.Equal(t, "Paid", stored.Name)
}

func TestLabelChatUsesTheAccountsChatKey(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name        string
		lidMigrated bool
		chat        string
		wantTarget  string
	}{
		{"phone account, phone chat", false, "628333333333", testPhone.String()},
		{"phone account, LID chat", false, testLID.String(), testPhone.String()},
		{"LID account, phone chat", true, "628333333333@s.whatsapp.net", testLID.String()},
		{"group", true, "120363000000000042@g.us", "120363000000000042@g.us"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newLabelTestEnv(t)
			env.client.lidMigrated = tc.lidMigrated
			require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid"}))

			response, err := env.service.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: tc.chat, LabelID: "5", Labeled: proto.Bool(true)})
			require.NoError(t, err)
			require.True(t, response.Labeled)
			require.Equal(t, []string{"label_jid", "5", tc.wantTarget}, env.lastIndex(t))
			require.True(t, env.patches[0].Mutations[0].Value.GetLabelAssociationAction().GetLabeled())

			labels, err := env.service.ChatLabels(ctx, domainLabel.ChatLabelsRequest{ChatJID: tc.chat})
			require.NoError(t, err)
			require.Len(t, labels.Data, 1)
			require.Equal(t, "Paid", labels.Data[0].Name)
		})
	}
}

func TestUnlabelChatRemovesEveryStoredSpelling(t *testing.T) {
	env := newLabelTestEnv(t)
	ctx := context.Background()
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid"}))
	// WhatsApp stored the same chat under both keys over time.
	require.NoError(t, env.repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelOwner, LabelID: "5", ChatJID: testPhone.String()}))
	require.NoError(t, env.repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelOwner, LabelID: "5", ChatJID: testLID.String()}))

	response, err := env.service.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: testPhone.String(), LabelID: "5", Labeled: proto.Bool(false)})
	require.NoError(t, err)
	require.False(t, response.Labeled)
	require.Equal(t, testPhone.String(), response.ChatJID)
	require.Len(t, env.patches, 1)
	require.Len(t, env.patches[0].Mutations, 2)
	targets := []string{env.patches[0].Mutations[0].Index[2], env.patches[0].Mutations[1].Index[2]}
	require.ElementsMatch(t, []string{testPhone.String(), testLID.String()}, targets)
	for _, mutation := range env.patches[0].Mutations {
		require.False(t, mutation.Value.GetLabelAssociationAction().GetLabeled())
	}

	labels, err := env.service.ChatLabels(ctx, domainLabel.ChatLabelsRequest{ChatJID: testLID.String()})
	require.NoError(t, err)
	require.Empty(t, labels.Data)
}

func TestLabelChatReusesTheStoredSpelling(t *testing.T) {
	env := newLabelTestEnv(t)
	env.client.lidMigrated = true
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid"}))
	require.NoError(t, env.repo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{DeviceID: labelOwner, LabelID: "5", ChatJID: testPhone.String()}))

	_, err := env.service.LabelChat(context.Background(), domainLabel.ChatLabelRequest{ChatJID: testLID.String(), LabelID: "5", Labeled: proto.Bool(true)})
	require.NoError(t, err)
	require.Equal(t, []string{"label_jid", "5", testPhone.String()}, env.lastIndex(t))
}

func TestLabelMessageBuildsTheMessageKey(t *testing.T) {
	env := newLabelTestEnv(t)
	ctx := context.Background()
	require.NoError(t, env.repo.UpsertLabel(&domainChatStorage.Label{DeviceID: labelOwner, LabelID: "5", Name: "Paid", Color: 2}))
	group := "120363000000000042@g.us"
	for _, message := range []*domainChatStorage.Message{
		{ID: "OWN1", ChatJID: testPhone.String(), DeviceID: labelOwner, Sender: labelOwner, IsFromMe: true, Content: "hi", Timestamp: time.Now()},
		{ID: "3EB0FFFFFFFFFFFFFFFFFFFFFF", ChatJID: testPhone.String(), DeviceID: labelOwner, Sender: testPhone.String(), Content: "hi", Timestamp: time.Now()},
		{ID: "3EB0GGGGGGGGGGGGGGGGGGGGGG", ChatJID: group, DeviceID: labelOwner, Sender: "628444444444@s.whatsapp.net", Content: "hi", Timestamp: time.Now()},
	} {
		require.NoError(t, env.repo.StoreChat(&domainChatStorage.Chat{JID: message.ChatJID, DeviceID: labelOwner, Name: "x", LastMessageTime: time.Now()}))
		require.NoError(t, env.repo.StoreMessage(message))
	}

	for _, tc := range []struct {
		phone, messageID string
		want             []string
	}{
		{"628333333333", "OWN1", []string{"label_message", "5", testPhone.String(), "OWN1", "1", "0"}},
		{"628333333333", "3EB0FFFFFFFFFFFFFFFFFFFFFF", []string{"label_message", "5", testPhone.String(), "3EB0FFFFFFFFFFFFFFFFFFFFFF", "0", "0"}},
		{group, "3EB0GGGGGGGGGGGGGGGGGGGGGG", []string{"label_message", "5", group, "3EB0GGGGGGGGGGGGGGGGGGGGGG", "0", "628444444444@s.whatsapp.net"}},
	} {
		response, err := env.service.LabelMessage(ctx, domainLabel.MessageLabelRequest{MessageID: tc.messageID, Phone: tc.phone, LabelID: "5", Labeled: proto.Bool(true)})
		require.NoError(t, err)
		require.True(t, response.Labeled)
		require.Equal(t, tc.want, env.lastIndex(t))
	}

	labels, err := env.service.MessageLabels(ctx, domainLabel.MessageLabelsRequest{MessageID: "OWN1", Phone: "628333333333"})
	require.NoError(t, err)
	require.Len(t, labels.Data, 1)
	require.Equal(t, int32(2), labels.Data[0].Color)

	messages, err := env.service.LabelMessages(ctx, domainLabel.LabelMessagesRequest{LabelID: "5"})
	require.NoError(t, err)
	require.Len(t, messages.Data, 3)

	_, err = env.service.LabelMessage(ctx, domainLabel.MessageLabelRequest{MessageID: "OWN1", Phone: "628333333333", LabelID: "5", Labeled: proto.Bool(false)})
	require.NoError(t, err)
	require.False(t, env.patches[len(env.patches)-1].Mutations[0].Value.GetLabelAssociationAction().GetLabeled())
	messages, err = env.service.LabelMessages(ctx, domainLabel.LabelMessagesRequest{LabelID: "5"})
	require.NoError(t, err)
	require.Len(t, messages.Data, 2)
}

func TestNextLabelIDs(t *testing.T) {
	id, order := nextLabelIDs(nil)
	require.Equal(t, "1", id)
	require.Equal(t, int32(1), order)
	id, order = nextLabelIDs([]*domainChatStorage.Label{{LabelID: "abc", OrderIndex: 9}, {LabelID: "3"}})
	require.Equal(t, "4", id)
	require.Equal(t, int32(10), order)
}
