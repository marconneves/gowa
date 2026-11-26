package validations

import (
	"context"
	"strings"
	"testing"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	"github.com/stretchr/testify/assert"
)

func int32Ptr(v int32) *int32 { return &v }
func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }

func TestValidateCreateLabel(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		request domainLabel.CreateLabelRequest
		wantErr string
	}{
		{"valid", domainLabel.CreateLabelRequest{Name: "VIP", Color: int32Ptr(0)}, ""},
		{"max color", domainLabel.CreateLabelRequest{Name: "VIP", Color: int32Ptr(19)}, ""},
		{"color too high", domainLabel.CreateLabelRequest{Name: "VIP", Color: int32Ptr(20)}, "color"},
		{"color negative", domainLabel.CreateLabelRequest{Name: "VIP", Color: int32Ptr(-1)}, "color"},
		{"color missing", domainLabel.CreateLabelRequest{Name: "VIP"}, "color"},
		{"name blank", domainLabel.CreateLabelRequest{Name: "  ", Color: int32Ptr(1)}, "name"},
		{"name too long", domainLabel.CreateLabelRequest{Name: strings.Repeat("a", 101), Color: int32Ptr(1)}, "name"},
	} {
		err := ValidateCreateLabel(ctx, &tc.request)
		if tc.wantErr == "" {
			assert.NoError(t, err, tc.name)
		} else {
			assert.ErrorContains(t, err, tc.wantErr, tc.name)
		}
	}
}

func TestValidateUpdateLabel(t *testing.T) {
	ctx := context.Background()
	request := domainLabel.UpdateLabelRequest{LabelID: " 5 ", Name: strPtr("  Paid ")}
	assert.NoError(t, ValidateUpdateLabel(ctx, &request))
	assert.Equal(t, "5", request.LabelID)
	assert.Equal(t, "Paid", *request.Name)

	assert.ErrorContains(t, ValidateUpdateLabel(ctx, &domainLabel.UpdateLabelRequest{LabelID: "5"}), "name or color")
	assert.ErrorContains(t, ValidateUpdateLabel(ctx, &domainLabel.UpdateLabelRequest{Color: int32Ptr(1)}), "label_id")
	assert.ErrorContains(t, ValidateUpdateLabel(ctx, &domainLabel.UpdateLabelRequest{LabelID: "5", Color: int32Ptr(25)}), "color")
	assert.NoError(t, ValidateUpdateLabel(ctx, &domainLabel.UpdateLabelRequest{LabelID: "5", Color: int32Ptr(0)}))
}

func TestValidateChatAndMessageLabel(t *testing.T) {
	ctx := context.Background()
	assert.NoError(t, ValidateChatLabel(ctx, &domainLabel.ChatLabelRequest{ChatJID: "628123@s.whatsapp.net", LabelID: "5", Labeled: boolPtr(false)}),
		"labeled=false is a valid request")
	assert.ErrorContains(t, ValidateChatLabel(ctx, &domainLabel.ChatLabelRequest{ChatJID: "628123@s.whatsapp.net", LabelID: "5"}), "labeled")
	assert.ErrorContains(t, ValidateChatLabel(ctx, &domainLabel.ChatLabelRequest{LabelID: "5", Labeled: boolPtr(true)}), "chat_jid")
	assert.ErrorContains(t, ValidateChatLabel(ctx, &domainLabel.ChatLabelRequest{ChatJID: "628123@s.whatsapp.net", Labeled: boolPtr(true)}), "label_id")

	assert.NoError(t, ValidateMessageLabel(ctx, &domainLabel.MessageLabelRequest{MessageID: "M", Phone: "628123", LabelID: "5", Labeled: boolPtr(true)}))
	assert.ErrorContains(t, ValidateMessageLabel(ctx, &domainLabel.MessageLabelRequest{Phone: "628123", LabelID: "5", Labeled: boolPtr(true)}), "message_id")
	assert.ErrorContains(t, ValidateMessageLabel(ctx, &domainLabel.MessageLabelRequest{MessageID: "M", LabelID: "5", Labeled: boolPtr(true)}), "phone")
	assert.ErrorContains(t, ValidateMessageLabels(ctx, &domainLabel.MessageLabelsRequest{MessageID: "M"}), "phone")
	assert.ErrorContains(t, ValidateLabelMessages(ctx, &domainLabel.LabelMessagesRequest{LabelID: " "}), "label_id")
}
