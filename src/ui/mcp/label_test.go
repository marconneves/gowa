package mcp

import (
	"context"
	"errors"
	"testing"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubLabelToolService struct {
	domainLabel.ILabelUsecase
	called  string
	request any
	err     error
}

func (s *stubLabelToolService) CreateLabel(_ context.Context, r domainLabel.CreateLabelRequest) (domainLabel.Label, error) {
	s.called, s.request = "create", r
	return domainLabel.Label{LabelID: "13", Name: r.Name}, s.err
}
func (s *stubLabelToolService) UpdateLabel(_ context.Context, r domainLabel.UpdateLabelRequest) (domainLabel.Label, error) {
	s.called, s.request = "update", r
	return domainLabel.Label{LabelID: r.LabelID}, s.err
}
func (s *stubLabelToolService) DeleteLabel(_ context.Context, r domainLabel.DeleteLabelRequest) (domainLabel.DeleteLabelResponse, error) {
	s.called, s.request = "delete", r
	return domainLabel.DeleteLabelResponse{LabelID: r.LabelID, Deleted: true}, s.err
}
func (s *stubLabelToolService) LabelChat(_ context.Context, r domainLabel.ChatLabelRequest) (domainLabel.ChatLabelResponse, error) {
	s.called, s.request = "label_chat", r
	return domainLabel.ChatLabelResponse{ChatJID: r.ChatJID, LabelID: r.LabelID, Labeled: *r.Labeled}, s.err
}
func (s *stubLabelToolService) ChatLabels(_ context.Context, r domainLabel.ChatLabelsRequest) (domainLabel.ChatLabelsResponse, error) {
	s.called, s.request = "chat_labels", r
	return domainLabel.ChatLabelsResponse{ChatJID: r.ChatJID}, s.err
}
func (s *stubLabelToolService) LabelMessage(_ context.Context, r domainLabel.MessageLabelRequest) (domainLabel.MessageLabelResponse, error) {
	s.called, s.request = "label_message", r
	return domainLabel.MessageLabelResponse{MessageID: r.MessageID, Labeled: *r.Labeled}, s.err
}
func (s *stubLabelToolService) MessageLabels(_ context.Context, r domainLabel.MessageLabelsRequest) (domainLabel.MessageLabelsResponse, error) {
	s.called, s.request = "message_labels", r
	return domainLabel.MessageLabelsResponse{MessageID: r.MessageID}, s.err
}
func (s *stubLabelToolService) LabelMessages(_ context.Context, r domainLabel.LabelMessagesRequest) (domainLabel.LabelMessagesResponse, error) {
	s.called, s.request = "label_messages", r
	return domainLabel.LabelMessagesResponse{LabelID: r.LabelID}, s.err
}

type stubLabelUserService struct {
	domainUser.IUserUsecase
	called  string
	labelID string
}

func (s *stubLabelUserService) MyListLabels(context.Context) (domainUser.MyListLabelsResponse, error) {
	s.called = "list"
	return domainUser.MyListLabelsResponse{Data: []domainUser.MyListLabelsResponseData{{LabelID: "5", Name: "Paid"}}}, nil
}
func (s *stubLabelUserService) MySyncLabels(context.Context) (domainUser.MyListLabelsResponse, error) {
	s.called = "sync"
	return domainUser.MyListLabelsResponse{}, nil
}
func (s *stubLabelUserService) MyListLabelChats(_ context.Context, labelID string) (domainUser.MyListLabelChatsResponse, error) {
	s.called, s.labelID = "label_chats", labelID
	return domainUser.MyListLabelChatsResponse{LabelID: labelID}, nil
}

func i32(v int32) *int32 { return &v }
func bptr(v bool) *bool  { return &v }
func sptr(v string) *string {
	return &v
}

func TestHandleLabelDispatch(t *testing.T) {
	for _, tc := range []struct {
		args   map[string]any
		called string
		want   any
	}{
		{map[string]any{"action": "create", "name": "VIP", "color": float64(3)}, "create",
			domainLabel.CreateLabelRequest{Name: "VIP", Color: i32(3)}},
		{map[string]any{"action": "update", "label_id": "5", "name": "Paid"}, "update",
			domainLabel.UpdateLabelRequest{LabelID: "5", Name: sptr("Paid")}},
		{map[string]any{"action": "update", "label_id": "5", "color": float64(0)}, "update",
			domainLabel.UpdateLabelRequest{LabelID: "5", Color: i32(0)}},
		{map[string]any{"action": "delete", "label_id": "5"}, "delete", domainLabel.DeleteLabelRequest{LabelID: "5"}},
		{map[string]any{"action": "label_chat", "label_id": "5", "chat_jid": "628123"}, "label_chat",
			domainLabel.ChatLabelRequest{ChatJID: "628123@s.whatsapp.net", LabelID: "5", Labeled: bptr(true)}},
		{map[string]any{"action": "unlabel_chat", "label_id": "5", "chat_jid": "123456789012345@lid"}, "label_chat",
			domainLabel.ChatLabelRequest{ChatJID: "123456789012345@lid", LabelID: "5", Labeled: bptr(false)}},
		{map[string]any{"action": "chat_labels", "chat_jid": "628123"}, "chat_labels",
			domainLabel.ChatLabelsRequest{ChatJID: "628123@s.whatsapp.net"}},
		{map[string]any{"action": "label_message", "label_id": "5", "chat_jid": "628123", "message_id": "M"}, "label_message",
			domainLabel.MessageLabelRequest{MessageID: "M", Phone: "628123@s.whatsapp.net", LabelID: "5", Labeled: bptr(true)}},
		{map[string]any{"action": "unlabel_message", "label_id": "5", "chat_jid": "628123", "message_id": "M"}, "label_message",
			domainLabel.MessageLabelRequest{MessageID: "M", Phone: "628123@s.whatsapp.net", LabelID: "5", Labeled: bptr(false)}},
		{map[string]any{"action": "message_labels", "chat_jid": "628123", "message_id": "M"}, "message_labels",
			domainLabel.MessageLabelsRequest{MessageID: "M", Phone: "628123@s.whatsapp.net"}},
		{map[string]any{"action": "label_messages", "label_id": "5"}, "label_messages", domainLabel.LabelMessagesRequest{LabelID: "5"}},
	} {
		svc := &stubLabelToolService{}
		res, err := InitMcpLabel(svc, &stubLabelUserService{}, &stubResolver{}).handleLabel(deviceCtx(), callReq(tc.args))
		require.NoError(t, err)
		assert.False(t, res.IsError, tc.args["action"])
		assert.Equal(t, tc.called, svc.called, tc.args["action"])
		assert.Equal(t, tc.want, svc.request, tc.args["action"])
		assert.NotNil(t, res.StructuredContent)
	}
}

func TestHandleLabelReadsThroughTheUserService(t *testing.T) {
	for _, action := range []string{"list", "sync", "label_chats"} {
		users := &stubLabelUserService{}
		res, err := InitMcpLabel(&stubLabelToolService{}, users, &stubResolver{}).handleLabel(deviceCtx(), callReq(map[string]any{"action": action, "label_id": "5"}))
		require.NoError(t, err)
		assert.False(t, res.IsError, action)
		assert.Equal(t, action, users.called)
	}
}

func TestHandleLabelErrors(t *testing.T) {
	svc := &stubLabelToolService{err: errors.New("labels can only be changed from a WhatsApp Business account")}
	res, err := InitMcpLabel(svc, &stubLabelUserService{}, &stubResolver{}).handleLabel(deviceCtx(), callReq(map[string]any{"action": "delete", "label_id": "5"}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "WhatsApp Business")

	res, err = InitMcpLabel(svc, &stubLabelUserService{}, &stubResolver{}).handleLabel(deviceCtx(), callReq(map[string]any{"action": "nope"}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
}
