// Package label holds the contracts for WhatsApp Business labels: creating,
// editing and deleting them, and putting them on chats and messages. Listing
// the stored labels and their chats lives in the user domain
// (GET /user/my/labels), which also rebuilds the store.
package label

import "context"

// MaxColor is the highest label color index the WhatsApp Business app offers.
// Colors are palette indexes (0-19), not RGB values.
const MaxColor = 19

// Label is one stored label of the device.
type Label struct {
	LabelID      string `json:"label_id"`
	Name         string `json:"name"`
	Color        int32  `json:"color"`
	Type         string `json:"type,omitempty"`
	PredefinedID int32  `json:"predefined_id,omitempty"`
	OrderIndex   int32  `json:"order_index"`
	IsActive     bool   `json:"is_active"`
	IsImmutable  bool   `json:"is_immutable"`
}

type CreateLabelRequest struct {
	Name  string `json:"name" form:"name"`
	Color *int32 `json:"color" form:"color"`
}

// UpdateLabelRequest renames a label and/or changes its color; an omitted
// field keeps its stored value.
type UpdateLabelRequest struct {
	LabelID string  `json:"label_id" uri:"label_id"`
	Name    *string `json:"name" form:"name"`
	Color   *int32  `json:"color" form:"color"`
}

type DeleteLabelRequest struct {
	LabelID string `json:"label_id" uri:"label_id"`
}

type DeleteLabelResponse struct {
	LabelID string `json:"label_id"`
	Deleted bool   `json:"deleted"`
}

// ChatLabelRequest puts a label on a chat (Labeled true) or takes it off.
type ChatLabelRequest struct {
	ChatJID string `json:"chat_jid" uri:"chat_jid"`
	LabelID string `json:"label_id" form:"label_id"`
	Labeled *bool  `json:"labeled" form:"labeled"`
}

type ChatLabelResponse struct {
	ChatJID string `json:"chat_jid"`
	LabelID string `json:"label_id"`
	Labeled bool   `json:"labeled"`
}

type ChatLabelsRequest struct {
	ChatJID string `json:"chat_jid" uri:"chat_jid"`
}

type ChatLabelsResponse struct {
	ChatJID string  `json:"chat_jid"`
	Data    []Label `json:"data"`
}

// MessageLabelRequest puts a label on one message of a chat (Labeled true)
// or takes it off. Phone is the chat (user or group) the message is in, as
// in the other /message routes.
type MessageLabelRequest struct {
	MessageID string `json:"message_id" uri:"message_id"`
	Phone     string `json:"phone" form:"phone"`
	LabelID   string `json:"label_id" form:"label_id"`
	Labeled   *bool  `json:"labeled" form:"labeled"`
}

type MessageLabelResponse struct {
	MessageID string `json:"message_id"`
	ChatJID   string `json:"chat_jid"`
	LabelID   string `json:"label_id"`
	Labeled   bool   `json:"labeled"`
}

type MessageLabelsRequest struct {
	MessageID string `json:"message_id" uri:"message_id"`
	Phone     string `json:"phone" query:"phone"`
}

type MessageLabelsResponse struct {
	MessageID string  `json:"message_id"`
	ChatJID   string  `json:"chat_jid"`
	Data      []Label `json:"data"`
}

type LabelMessagesRequest struct {
	LabelID string `json:"label_id" uri:"label_id"`
}

// LabelMessage is one labeled message. ChatJID is the phone JID when the
// chat's LID resolves to one; ChatLID is set when the label was stored for a LID.
type LabelMessage struct {
	ChatJID   string `json:"chat_jid"`
	ChatLID   string `json:"chat_lid,omitempty"`
	MessageID string `json:"message_id"`
}

type LabelMessagesResponse struct {
	LabelID string         `json:"label_id"`
	Data    []LabelMessage `json:"data"`
}

// ILabelUsecase writes WhatsApp Business labels through app state patches and
// reads the label store of the device carried by the context.
type ILabelUsecase interface {
	CreateLabel(ctx context.Context, request CreateLabelRequest) (response Label, err error)
	UpdateLabel(ctx context.Context, request UpdateLabelRequest) (response Label, err error)
	DeleteLabel(ctx context.Context, request DeleteLabelRequest) (response DeleteLabelResponse, err error)
	LabelChat(ctx context.Context, request ChatLabelRequest) (response ChatLabelResponse, err error)
	ChatLabels(ctx context.Context, request ChatLabelsRequest) (response ChatLabelsResponse, err error)
	LabelMessage(ctx context.Context, request MessageLabelRequest) (response MessageLabelResponse, err error)
	MessageLabels(ctx context.Context, request MessageLabelsRequest) (response MessageLabelsResponse, err error)
	LabelMessages(ctx context.Context, request LabelMessagesRequest) (response LabelMessagesResponse, err error)
}
