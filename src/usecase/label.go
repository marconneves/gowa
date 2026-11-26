package usecase

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	domainChatStorage "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/chatstorage"
	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/validations"
	"github.com/sirupsen/logrus"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/appstate"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

// Label app state mutations use version 3, as in whatsmeow's appstate builders.
const labelMutationVersion = 3

// labelClient is the part of a WhatsApp client the label usecase needs. The
// usecase reads it through a resolver so tests can run without a connection.
type labelClient struct {
	deviceID string
	ownJID   types.JID
	// lidMigrated is true when the account's chats are keyed by LID.
	lidMigrated bool
	lids        labelLIDStore
	client      *whatsmeow.Client
}

type labelLIDStore interface {
	GetPNForLID(ctx context.Context, lid types.JID) (types.JID, error)
	GetLIDForPN(ctx context.Context, pn types.JID) (types.JID, error)
}

type serviceLabel struct {
	chatStorageRepo domainChatStorage.IChatStorageRepository
	// resolveClientFn returns the logged-in client of the device in ctx.
	resolveClientFn func(ctx context.Context) (*labelClient, error)
	// sendAppStateFn sends an app state patch for the client.
	sendAppStateFn func(ctx context.Context, client *labelClient, patch appstate.PatchInfo) error
	// isBusinessFn reports whether the client's account is a WhatsApp Business account.
	isBusinessFn func(ctx context.Context, client *labelClient) (bool, error)
	// refreshFn pulls the latest label app state before a label is created,
	// so a new ID does not reuse one created on the phone moments ago.
	refreshFn func(ctx context.Context, client *labelClient) error
}

func NewLabelService(chatStorageRepo domainChatStorage.IChatStorageRepository) domainLabel.ILabelUsecase {
	return &serviceLabel{
		chatStorageRepo: chatStorageRepo,
		resolveClientFn: resolveLabelClient,
		sendAppStateFn: func(ctx context.Context, client *labelClient, patch appstate.PatchInfo) error {
			return client.client.SendAppState(ctx, patch)
		},
		isBusinessFn: isBusinessAccount,
		refreshFn: func(ctx context.Context, client *labelClient) error {
			return client.client.FetchAppState(ctx, appstate.WAPatchRegular, false, false)
		},
	}
}

func resolveLabelClient(ctx context.Context) (*labelClient, error) {
	client := whatsapp.ClientFromContext(ctx)
	if client == nil {
		return nil, pkgError.ErrWaCLI
	}
	utils.MustLogin(client)
	if client.Store == nil || client.Store.ID == nil {
		return nil, pkgError.ErrNotLoggedIn
	}
	resolved := &labelClient{
		deviceID:    client.Store.ID.ToNonAD().String(),
		ownJID:      client.Store.ID.ToNonAD(),
		lidMigrated: client.Store.LIDMigrationTimestamp > 0,
		client:      client,
	}
	if client.Store.LIDs != nil {
		resolved.lids = client.Store.LIDs
	}
	return resolved, nil
}

// businessAccounts caches the remote business check per account.
var businessAccounts sync.Map

// isBusinessAccount reports whether the account is a WhatsApp Business
// account. Pairing stores the business name and the primary device platform
// ("smba"/"smbi" for the Business app); when neither says so, the account's
// own business profile is queried once, since a consumer account has none.
func isBusinessAccount(ctx context.Context, client *labelClient) (bool, error) {
	store := client.client.Store
	if strings.TrimSpace(store.BusinessName) != "" || strings.HasPrefix(strings.ToLower(store.Platform), "smb") {
		return true, nil
	}
	if cached, ok := businessAccounts.Load(client.deviceID); ok {
		return cached.(bool), nil
	}
	profile, err := client.client.GetBusinessProfile(ctx, client.ownJID)
	isBusiness := err == nil && profile != nil && !profile.JID.IsEmpty()
	if err != nil && ctx.Err() != nil {
		return false, err
	}
	businessAccounts.Store(client.deviceID, isBusiness)
	return isBusiness, nil
}

// requireBusiness resolves the client and refuses consumer accounts: label
// writes are a WhatsApp Business feature.
func (service serviceLabel) requireBusiness(ctx context.Context) (*labelClient, error) {
	client, err := service.resolveClientFn(ctx)
	if err != nil {
		return nil, err
	}
	isBusiness, err := service.isBusinessFn(ctx, client)
	if err != nil {
		return nil, fmt.Errorf("failed to check whether the account is a WhatsApp Business account: %w", err)
	}
	if !isBusiness {
		return nil, pkgError.ErrNotBusinessAccount
	}
	return client, nil
}

func (service serviceLabel) storedLabel(deviceID, labelID string) (*domainChatStorage.Label, error) {
	label, err := service.chatStorageRepo.GetLabel(deviceID, labelID)
	if err != nil {
		return nil, err
	}
	if label == nil {
		return nil, pkgError.ErrLabelNotFound
	}
	return label, nil
}

func toDomainLabel(label *domainChatStorage.Label) domainLabel.Label {
	return domainLabel.Label{
		LabelID:      label.LabelID,
		Name:         label.Name,
		Color:        label.Color,
		Type:         label.Type,
		PredefinedID: label.PredefinedID,
		OrderIndex:   label.OrderIndex,
		IsActive:     label.IsActive,
		IsImmutable:  label.IsImmutable,
	}
}

// labelEditAction is the full label_edit value for a label. A set replaces
// the whole stored value on every device, so fields the caller did not change
// (order, predefined ID, type) are sent as they are stored.
func labelEditAction(label *domainChatStorage.Label, deleted bool) *waSyncAction.LabelEditAction {
	action := &waSyncAction.LabelEditAction{
		Name:       proto.String(label.Name),
		Color:      proto.Int32(label.Color),
		Deleted:    proto.Bool(deleted),
		OrderIndex: proto.Int32(label.OrderIndex),
	}
	if label.PredefinedID != 0 {
		action.PredefinedID = proto.Int32(label.PredefinedID)
	}
	if label.IsActive {
		action.IsActive = proto.Bool(true)
	}
	if value, ok := waSyncAction.LabelEditAction_ListType_value[label.Type]; ok && label.Type != "" {
		action.Type = waSyncAction.LabelEditAction_ListType(value).Enum()
	}
	return action
}

func labelEditPatch(labelID string, action *waSyncAction.LabelEditAction) appstate.PatchInfo {
	return appstate.PatchInfo{
		Type: appstate.WAPatchRegular,
		Mutations: []appstate.MutationInfo{{
			Index:   []string{appstate.IndexLabelEdit, labelID},
			Version: labelMutationVersion,
			Value:   &waSyncAction.SyncActionValue{LabelEditAction: action},
		}},
	}
}

func labelAssociationValue(labeled bool) *waSyncAction.SyncActionValue {
	return &waSyncAction.SyncActionValue{
		LabelAssociationAction: &waSyncAction.LabelAssociationAction{Labeled: proto.Bool(labeled)},
	}
}

// nextLabelIDs returns a new label ID and order index: one past the highest
// numeric ID and order index stored for the device. WhatsApp label IDs are
// numeric strings chosen by the client that creates the label.
func nextLabelIDs(labels []*domainChatStorage.Label) (string, int32) {
	maxID := int64(0)
	maxOrder := int32(0)
	for _, label := range labels {
		if id, err := strconv.ParseInt(label.LabelID, 10, 64); err == nil && id > maxID {
			maxID = id
		}
		if label.OrderIndex > maxOrder {
			maxOrder = label.OrderIndex
		}
	}
	return strconv.FormatInt(maxID+1, 10), maxOrder + 1
}

func (service serviceLabel) CreateLabel(ctx context.Context, request domainLabel.CreateLabelRequest) (response domainLabel.Label, err error) {
	if err = validations.ValidateCreateLabel(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.requireBusiness(ctx)
	if err != nil {
		return response, err
	}
	if service.refreshFn != nil {
		if refreshErr := service.refreshFn(ctx, client); refreshErr != nil {
			logrus.WithError(refreshErr).Warn("Failed to refresh label app state before creating a label")
		}
	}
	labels, err := service.chatStorageRepo.ListLabels(client.deviceID)
	if err != nil {
		return response, err
	}
	labelID, orderIndex := nextLabelIDs(labels)
	label := &domainChatStorage.Label{
		DeviceID:   client.deviceID,
		LabelID:    labelID,
		Name:       request.Name,
		Color:      *request.Color,
		OrderIndex: orderIndex,
	}
	action := labelEditAction(label, false)
	if err = service.sendAppStateFn(ctx, client, labelEditPatch(labelID, action)); err != nil {
		return response, fmt.Errorf("failed to create label: %w", err)
	}
	// The resync that follows the send stores it as well; store it now so the
	// caller can use the label at once.
	stored := whatsapp.LabelFromEditAction(client.deviceID, labelID, action)
	if err = service.chatStorageRepo.UpsertLabel(stored); err != nil {
		return response, err
	}
	return toDomainLabel(stored), nil
}

func (service serviceLabel) UpdateLabel(ctx context.Context, request domainLabel.UpdateLabelRequest) (response domainLabel.Label, err error) {
	if err = validations.ValidateUpdateLabel(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.requireBusiness(ctx)
	if err != nil {
		return response, err
	}
	label, err := service.storedLabel(client.deviceID, request.LabelID)
	if err != nil {
		return response, err
	}
	if label.IsImmutable {
		return response, pkgError.ValidationError("label " + label.LabelID + " is immutable and cannot be edited")
	}
	if request.Name != nil {
		label.Name = *request.Name
	}
	if request.Color != nil {
		label.Color = *request.Color
	}
	action := labelEditAction(label, false)
	if err = service.sendAppStateFn(ctx, client, labelEditPatch(label.LabelID, action)); err != nil {
		return response, fmt.Errorf("failed to update label: %w", err)
	}
	if err = service.chatStorageRepo.UpsertLabel(label); err != nil {
		return response, err
	}
	return toDomainLabel(label), nil
}

func (service serviceLabel) DeleteLabel(ctx context.Context, request domainLabel.DeleteLabelRequest) (response domainLabel.DeleteLabelResponse, err error) {
	if err = validations.ValidateDeleteLabel(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.requireBusiness(ctx)
	if err != nil {
		return response, err
	}
	label, err := service.storedLabel(client.deviceID, request.LabelID)
	if err != nil {
		return response, err
	}
	if label.IsImmutable {
		return response, pkgError.ValidationError("label " + label.LabelID + " is immutable and cannot be deleted")
	}
	if err = service.sendAppStateFn(ctx, client, labelEditPatch(label.LabelID, labelEditAction(label, true))); err != nil {
		return response, fmt.Errorf("failed to delete label: %w", err)
	}
	if err = service.chatStorageRepo.DeleteLabel(client.deviceID, label.LabelID); err != nil {
		return response, err
	}
	return domainLabel.DeleteLabelResponse{LabelID: label.LabelID, Deleted: true}, nil
}

// chatSpellings returns the keys a chat can be stored under: its phone JID
// and, for a user, its LID, with preferred first. preferred is the spelling a
// new label is written under: the LID once the account's chats moved to LIDs,
// the phone JID otherwise. Groups have a single spelling.
func chatSpellings(ctx context.Context, client *labelClient, raw string) (preferred types.JID, spellings []string, err error) {
	jid, err := utils.ParseJID(raw)
	if err != nil {
		return types.JID{}, nil, pkgError.InvalidJID(err.Error())
	}
	jid = jid.ToNonAD()
	var pn, lid types.JID
	switch jid.Server {
	case types.HiddenUserServer:
		lid = jid
		if client.lids != nil {
			if mapped, lookupErr := client.lids.GetPNForLID(ctx, jid); lookupErr == nil && !mapped.IsEmpty() {
				pn = mapped.ToNonAD()
			}
		}
	case types.DefaultUserServer:
		pn = jid
		if client.lids != nil {
			if mapped, lookupErr := client.lids.GetLIDForPN(ctx, jid); lookupErr == nil && !mapped.IsEmpty() {
				lid = mapped.ToNonAD()
			}
		}
	default:
		return jid, []string{jid.String()}, nil
	}

	switch {
	case !lid.IsEmpty() && (client.lidMigrated || pn.IsEmpty()):
		preferred = lid
	default:
		preferred = pn
	}
	spellings = []string{preferred.String()}
	for _, other := range []types.JID{pn, lid} {
		if !other.IsEmpty() && other != preferred {
			spellings = append(spellings, other.String())
		}
	}
	return preferred, spellings, nil
}

func (service serviceLabel) LabelChat(ctx context.Context, request domainLabel.ChatLabelRequest) (response domainLabel.ChatLabelResponse, err error) {
	if err = validations.ValidateChatLabel(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.requireBusiness(ctx)
	if err != nil {
		return response, err
	}
	if _, err = service.storedLabel(client.deviceID, request.LabelID); err != nil {
		return response, err
	}
	preferred, spellings, err := chatSpellings(ctx, client, request.ChatJID)
	if err != nil {
		return response, err
	}
	labeled := *request.Labeled

	// Write the association under the spelling WhatsApp already has for this
	// chat, so labeling is idempotent and unlabeling removes the real entry.
	existing, err := service.chatStorageRepo.ListLabelAssociationsByChat(client.deviceID, spellings)
	if err != nil {
		return response, err
	}
	var targets []string
	for _, association := range existing {
		if association.LabelID == request.LabelID {
			targets = append(targets, association.ChatJID)
		}
	}
	if labeled && len(targets) > 0 {
		targets = targets[:1]
	}
	if len(targets) == 0 {
		targets = []string{preferred.String()}
	}

	patch := appstate.PatchInfo{Type: appstate.WAPatchRegular}
	for _, target := range targets {
		patch.Mutations = append(patch.Mutations, appstate.MutationInfo{
			Index:   []string{appstate.IndexLabelAssociationChat, request.LabelID, target},
			Version: labelMutationVersion,
			Value:   labelAssociationValue(labeled),
		})
	}
	if err = service.sendAppStateFn(ctx, client, patch); err != nil {
		return response, fmt.Errorf("failed to update chat label: %w", err)
	}
	for _, target := range targets {
		if labeled {
			err = service.chatStorageRepo.UpsertLabelAssociation(&domainChatStorage.LabelAssociation{
				DeviceID: client.deviceID, LabelID: request.LabelID, ChatJID: target,
			})
		} else {
			err = service.chatStorageRepo.DeleteLabelAssociation(client.deviceID, request.LabelID, target)
		}
		if err != nil {
			return response, err
		}
	}
	return domainLabel.ChatLabelResponse{ChatJID: displayChatJID(preferred, spellings), LabelID: request.LabelID, Labeled: labeled}, nil
}

// displayChatJID reports a chat by its phone JID when one is known.
func displayChatJID(preferred types.JID, spellings []string) string {
	for _, spelling := range spellings {
		if strings.HasSuffix(spelling, "@"+types.DefaultUserServer) {
			return spelling
		}
	}
	return preferred.String()
}

// labelsFor returns the stored labels with the given IDs in display order.
func (service serviceLabel) labelsFor(deviceID string, labelIDs []string) ([]domainLabel.Label, error) {
	if len(labelIDs) == 0 {
		return []domainLabel.Label{}, nil
	}
	wanted := make(map[string]bool, len(labelIDs))
	for _, id := range labelIDs {
		wanted[id] = true
	}
	labels, err := service.chatStorageRepo.ListLabels(deviceID)
	if err != nil {
		return nil, err
	}
	result := make([]domainLabel.Label, 0, len(wanted))
	for _, label := range labels {
		if wanted[label.LabelID] {
			result = append(result, toDomainLabel(label))
		}
	}
	return result, nil
}

func (service serviceLabel) ChatLabels(ctx context.Context, request domainLabel.ChatLabelsRequest) (response domainLabel.ChatLabelsResponse, err error) {
	if err = validations.ValidateChatLabels(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.resolveClientFn(ctx)
	if err != nil {
		return response, err
	}
	preferred, spellings, err := chatSpellings(ctx, client, request.ChatJID)
	if err != nil {
		return response, err
	}
	associations, err := service.chatStorageRepo.ListLabelAssociationsByChat(client.deviceID, spellings)
	if err != nil {
		return response, err
	}
	labelIDs := make([]string, 0, len(associations))
	for _, association := range associations {
		labelIDs = append(labelIDs, association.LabelID)
	}
	response.ChatJID = displayChatJID(preferred, spellings)
	response.Data, err = service.labelsFor(client.deviceID, labelIDs)
	return response, err
}

// messageKey returns the from-me flag and participant of a message's app
// state index: participant is "0" for one-to-one chats and own messages, and
// the sender in a group, as in whatsmeow's BuildStar.
func (service serviceLabel) messageKey(client *labelClient, spellings []string, messageID string) (fromMe string, participant string) {
	fromMe, participant = "0", "0"
	for _, chatJID := range spellings {
		message, err := service.chatStorageRepo.GetMessageByIDChatAndDevice(client.deviceID, chatJID, messageID)
		if err != nil || message == nil {
			continue
		}
		if message.IsFromMe {
			return "1", "0"
		}
		if strings.HasSuffix(chatJID, "@"+types.GroupServer) && message.Sender != "" {
			if sender, parseErr := types.ParseJID(message.Sender); parseErr == nil {
				return "0", sender.ToNonAD().String()
			}
		}
		return "0", "0"
	}
	// Not stored: as BuildStar's caller in this codebase does, treat the
	// short IDs this server generates as own messages.
	if len(messageID) <= 22 {
		fromMe = "1"
	}
	return fromMe, participant
}

func (service serviceLabel) LabelMessage(ctx context.Context, request domainLabel.MessageLabelRequest) (response domainLabel.MessageLabelResponse, err error) {
	if err = validations.ValidateMessageLabel(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.requireBusiness(ctx)
	if err != nil {
		return response, err
	}
	if _, err = service.storedLabel(client.deviceID, request.LabelID); err != nil {
		return response, err
	}
	utils.SanitizePhone(&request.Phone)
	preferred, spellings, err := chatSpellings(ctx, client, request.Phone)
	if err != nil {
		return response, err
	}
	labeled := *request.Labeled

	existing, err := service.chatStorageRepo.ListLabelMessageAssociations(client.deviceID, request.LabelID, spellings, request.MessageID)
	if err != nil {
		return response, err
	}
	targets := make([]string, 0, len(existing))
	for _, association := range existing {
		targets = append(targets, association.ChatJID)
	}
	if labeled && len(targets) > 0 {
		targets = targets[:1]
	}
	if len(targets) == 0 {
		targets = []string{preferred.String()}
	}

	fromMe, participant := service.messageKey(client, spellings, request.MessageID)
	patch := appstate.PatchInfo{Type: appstate.WAPatchRegular}
	for _, target := range targets {
		patch.Mutations = append(patch.Mutations, appstate.MutationInfo{
			Index:   []string{appstate.IndexLabelAssociationMessage, request.LabelID, target, request.MessageID, fromMe, participant},
			Version: labelMutationVersion,
			Value:   labelAssociationValue(labeled),
		})
	}
	if err = service.sendAppStateFn(ctx, client, patch); err != nil {
		return response, fmt.Errorf("failed to update message label: %w", err)
	}
	for _, target := range targets {
		if labeled {
			err = service.chatStorageRepo.UpsertLabelMessageAssociation(&domainChatStorage.LabelMessageAssociation{
				DeviceID: client.deviceID, LabelID: request.LabelID, ChatJID: target, MessageID: request.MessageID,
			})
		} else {
			err = service.chatStorageRepo.DeleteLabelMessageAssociation(client.deviceID, request.LabelID, target, request.MessageID)
		}
		if err != nil {
			return response, err
		}
	}
	return domainLabel.MessageLabelResponse{
		MessageID: request.MessageID,
		ChatJID:   displayChatJID(preferred, spellings),
		LabelID:   request.LabelID,
		Labeled:   labeled,
	}, nil
}

func (service serviceLabel) MessageLabels(ctx context.Context, request domainLabel.MessageLabelsRequest) (response domainLabel.MessageLabelsResponse, err error) {
	if err = validations.ValidateMessageLabels(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.resolveClientFn(ctx)
	if err != nil {
		return response, err
	}
	utils.SanitizePhone(&request.Phone)
	preferred, spellings, err := chatSpellings(ctx, client, request.Phone)
	if err != nil {
		return response, err
	}
	associations, err := service.chatStorageRepo.ListLabelMessageAssociations(client.deviceID, "", spellings, request.MessageID)
	if err != nil {
		return response, err
	}
	labelIDs := make([]string, 0, len(associations))
	for _, association := range associations {
		labelIDs = append(labelIDs, association.LabelID)
	}
	response.MessageID = request.MessageID
	response.ChatJID = displayChatJID(preferred, spellings)
	response.Data, err = service.labelsFor(client.deviceID, labelIDs)
	return response, err
}

func (service serviceLabel) LabelMessages(ctx context.Context, request domainLabel.LabelMessagesRequest) (response domainLabel.LabelMessagesResponse, err error) {
	if err = validations.ValidateLabelMessages(ctx, &request); err != nil {
		return response, err
	}
	client, err := service.resolveClientFn(ctx)
	if err != nil {
		return response, err
	}
	if _, err = service.storedLabel(client.deviceID, request.LabelID); err != nil {
		return response, err
	}
	associations, err := service.chatStorageRepo.ListLabelMessageAssociations(client.deviceID, request.LabelID, nil, "")
	if err != nil {
		return response, err
	}
	response.LabelID = request.LabelID
	response.Data = make([]domainLabel.LabelMessage, 0, len(associations))
	seen := make(map[string]bool, len(associations))
	for _, association := range associations {
		row := domainLabel.LabelMessage{ChatJID: association.ChatJID, MessageID: association.MessageID}
		if jid, parseErr := types.ParseJID(association.ChatJID); parseErr == nil && jid.Server == types.HiddenUserServer {
			row.ChatLID = association.ChatJID
			if client.lids != nil {
				if pn, lookupErr := client.lids.GetPNForLID(ctx, jid); lookupErr == nil && !pn.IsEmpty() {
					row.ChatJID = pn.ToNonAD().String()
				}
			}
		}
		key := row.ChatJID + "/" + row.MessageID
		if seen[key] {
			continue
		}
		seen[key] = true
		response.Data = append(response.Data, row)
	}
	sort.SliceStable(response.Data, func(i, j int) bool {
		if response.Data[i].ChatJID != response.Data[j].ChatJID {
			return response.Data[i].ChatJID < response.Data[j].ChatJID
		}
		return response.Data[i].MessageID < response.Data[j].MessageID
	})
	return response, nil
}
