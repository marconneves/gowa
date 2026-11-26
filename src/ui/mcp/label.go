package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	domainUser "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/user"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	mcpg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// LabelHandler exposes the WhatsApp Business label routes as one tool, with
// the same actions as REST: /user/my/labels*, /chat/:chat_jid/label(s) and
// /message/:message_id/label(s).
type LabelHandler struct {
	labelService domainLabel.ILabelUsecase
	userService  domainUser.IUserUsecase
	resolver     deviceResolver
}

func InitMcpLabel(labelService domainLabel.ILabelUsecase, userService domainUser.IUserUsecase, resolver deviceResolver) *LabelHandler {
	return &LabelHandler{labelService: labelService, userService: userService, resolver: resolver}
}

func (h *LabelHandler) AddLabelTools(mcpServer *server.MCPServer) {
	tool := mcpg.NewTool("whatsapp_label",
		mcpg.WithDescription("Manage WhatsApp Business labels: list, sync (rebuild from WhatsApp), create, update (rename/recolor), delete, label_chat/unlabel_chat, label_message/unlabel_message, chat_labels, message_labels, label_chats, label_messages. Colors are palette indexes 0-19. Writes need a WhatsApp Business account."),
		mcpg.WithTitleAnnotation("Labels"),
		mcpg.WithReadOnlyHintAnnotation(false),
		mcpg.WithDestructiveHintAnnotation(true),
		mcpg.WithIdempotentHintAnnotation(false),
		mcpg.WithRawInputSchema(json.RawMessage(labelSchema)),
	)
	// NewTool defaults InputSchema.Type to "object"; clear it so only
	// RawInputSchema is set, or MarshalJSON rejects the tool as conflicting.
	tool.InputSchema = mcpg.ToolInputSchema{}
	mcpServer.AddTool(tool, h.handleLabel)
}

func optionalInt32(request mcpg.CallToolRequest, key string) *int32 {
	args := request.GetArguments()
	if _, ok := args[key]; !ok {
		return nil
	}
	value := int32(request.GetInt(key, 0))
	return &value
}

func optionalString(request mcpg.CallToolRequest, key string) *string {
	args := request.GetArguments()
	if _, ok := args[key]; !ok {
		return nil
	}
	value := request.GetString(key, "")
	return &value
}

func (h *LabelHandler) handleLabel(ctx context.Context, request mcpg.CallToolRequest) (*mcpg.CallToolResult, error) {
	ctx, _, err := resolveDeviceContext(ctx, request, h.resolver)
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}

	action, err := request.RequireString("action")
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}
	labelID := strings.TrimSpace(request.GetString("label_id", ""))
	messageID := strings.TrimSpace(request.GetString("message_id", ""))
	// As in whatsapp_chat: a bare number gets @s.whatsapp.net, a bare ID over 15 digits gets @g.us.
	chatJID := strings.TrimSpace(request.GetString("chat_jid", ""))
	utils.SanitizePhone(&chatJID)
	labeled := strings.HasPrefix(action, "label_") && action != "label_chats" && action != "label_messages"

	var resp any
	switch action {
	case "list":
		resp, err = h.userService.MyListLabels(ctx)
	case "sync":
		resp, err = h.userService.MySyncLabels(ctx)
	case "label_chats":
		resp, err = h.userService.MyListLabelChats(ctx, labelID)
	case "create":
		resp, err = h.labelService.CreateLabel(ctx, domainLabel.CreateLabelRequest{
			Name:  request.GetString("name", ""),
			Color: optionalInt32(request, "color"),
		})
	case "update":
		resp, err = h.labelService.UpdateLabel(ctx, domainLabel.UpdateLabelRequest{
			LabelID: labelID,
			Name:    optionalString(request, "name"),
			Color:   optionalInt32(request, "color"),
		})
	case "delete":
		resp, err = h.labelService.DeleteLabel(ctx, domainLabel.DeleteLabelRequest{LabelID: labelID})
	case "label_chat", "unlabel_chat":
		resp, err = h.labelService.LabelChat(ctx, domainLabel.ChatLabelRequest{ChatJID: chatJID, LabelID: labelID, Labeled: &labeled})
	case "chat_labels":
		resp, err = h.labelService.ChatLabels(ctx, domainLabel.ChatLabelsRequest{ChatJID: chatJID})
	case "label_message", "unlabel_message":
		resp, err = h.labelService.LabelMessage(ctx, domainLabel.MessageLabelRequest{
			MessageID: messageID, Phone: chatJID, LabelID: labelID, Labeled: &labeled,
		})
	case "message_labels":
		resp, err = h.labelService.MessageLabels(ctx, domainLabel.MessageLabelsRequest{MessageID: messageID, Phone: chatJID})
	case "label_messages":
		resp, err = h.labelService.LabelMessages(ctx, domainLabel.LabelMessagesRequest{LabelID: labelID})
	default:
		return mcpg.NewToolResultError(fmt.Sprintf("unknown label action: %s", action)), nil
	}
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}
	return mcpg.NewToolResultStructuredOnly(resp), nil
}
