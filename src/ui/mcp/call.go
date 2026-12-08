package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	mcpg "github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// CallHandler exposes the call routes as one tool: call logs and rejecting incoming
// calls (always), plus live calls (WHATSAPP_CALL_AUDIO). A live call's media flows
// through a browser over WebRTC (the dashboard or POST /call/:call_id/media): a call
// started here rings with silence until an operator joins it from the dashboard.
type CallHandler struct {
	service  domainCall.ICallUsecase
	resolver deviceResolver
}

func InitMcpCall(service domainCall.ICallUsecase, resolver deviceResolver) *CallHandler {
	return &CallHandler{service: service, resolver: resolver}
}

func (h *CallHandler) AddCallTools(mcpServer *server.MCPServer) {
	tool := mcpg.NewTool("whatsapp_call",
		mcpg.WithDescription("WhatsApp calls: logs (incoming and outgoing call history), reject (decline an incoming call: caller_jid + call_id from call.offer, or just call_id for a live ringing call), and live calls when WHATSAPP_CALL_AUDIO is on: start (voice or video), answer (a ringing incoming call), active, get, end, recording (download path). Live call audio/video is bridged to an operator's browser; a call started here is silent until someone joins it from the dashboard. Experimental unofficial VoIP client: ban risk."),
		mcpg.WithTitleAnnotation("Calls"),
		mcpg.WithReadOnlyHintAnnotation(false),
		mcpg.WithDestructiveHintAnnotation(true),
		mcpg.WithIdempotentHintAnnotation(false),
		mcpg.WithRawInputSchema(json.RawMessage(callSchema)),
	)
	tool.InputSchema = mcpg.ToolInputSchema{}
	mcpServer.AddTool(tool, h.handleCall)
}

func (h *CallHandler) handleCall(ctx context.Context, request mcpg.CallToolRequest) (*mcpg.CallToolResult, error) {
	ctx, _, err := resolveDeviceContext(ctx, request, h.resolver)
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}
	action, err := request.RequireString("action")
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}
	callID := strings.TrimSpace(request.GetString("call_id", ""))

	var resp any
	switch action {
	case "logs":
		chatJID := strings.TrimSpace(request.GetString("chat_jid", ""))
		utils.SanitizePhone(&chatJID)
		resp, err = h.service.ListCallLogs(ctx, domainCall.ListCallLogsRequest{
			ChatJID: chatJID,
			Limit:   request.GetInt("limit", 25),
			Offset:  request.GetInt("offset", 0),
		})
	case "reject":
		if strings.TrimSpace(request.GetString("caller_jid", "")) == "" {
			// A live incoming call (WHATSAPP_CALL_AUDIO) is declined by its id alone.
			resp, err = h.service.RejectLiveCall(ctx, callID)
			break
		}
		err = h.service.RejectCall(ctx, request.GetString("caller_jid", ""), callID)
		resp = map[string]any{"rejected": err == nil, "call_id": callID}
	case "answer":
		resp, err = h.service.AnswerCall(ctx, callID)
	case "start":
		resp, err = h.service.StartCall(ctx, domainCall.StartCallRequest{
			Phone: request.GetString("phone", ""),
			Video: request.GetBool("video", false),
		})
	case "active":
		var info *domainCall.CallInfo
		info, err = h.service.GetActiveCall(ctx)
		resp = map[string]any{"active": info != nil, "call": info}
	case "get":
		resp, err = h.service.GetCall(ctx, callID)
	case "end":
		resp, err = h.service.EndCall(ctx, callID)
	case "recording":
		var rec domainCall.CallRecording
		rec, err = h.service.GetCallRecording(ctx, callID)
		if err == nil {
			resp = map[string]any{
				"call_id":  callID,
				"filename": rec.Filename,
				"format":   "audio/wav, 16 kHz, 16-bit, stereo (left = operator, right = other party)",
				"download": "GET /call/" + callID + "/recording (add ?channels=mono for a mono mix), with this device's X-Device-Id",
			}
		}
	default:
		return mcpg.NewToolResultError(fmt.Sprintf("unknown call action: %s", action)), nil
	}
	if err != nil {
		return mcpg.NewToolResultError(err.Error()), nil
	}
	return mcpg.NewToolResultStructuredOnly(resp), nil
}

const callSchema = `{
  "type": "object",
  "required": ["action"],
  "properties": {
    "action": {"type": "string", "enum": ["logs","reject","start","answer","active","get","end","recording"], "description": "logs: call history (both directions). reject: decline an incoming call. start/answer/active/get/end/recording: live calls (WHATSAPP_CALL_AUDIO)."},
    "device_id": {"type": "string", "description": "Act as this device instead of the connection default"},
    "call_id": {"type": "string", "minLength": 1, "description": "Call ID (from start, active, logs or a call webhook)"},
    "caller_jid": {"type": "string", "minLength": 1, "description": "reject: the caller JID from the call.offer webhook (omit to decline a live ringing call by call_id)"},
    "phone": {"type": "string", "minLength": 5, "description": "start: number with country code, or a JID"},
    "video": {"type": "boolean", "description": "start: place a video call"},
    "chat_jid": {"type": "string", "description": "logs: only this chat (a bare number becomes a user JID)"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 1000, "description": "logs: page size (default 25)"},
    "offset": {"type": "integer", "minimum": 0, "description": "logs: page offset"}
  },
  "allOf": [
    {"if": {"properties": {"action": {"const": "reject"}}}, "then": {"required": ["call_id"]}},
    {"if": {"properties": {"action": {"const": "start"}}}, "then": {"required": ["phone"]}},
    {"if": {"properties": {"action": {"enum": ["get","end","answer","recording"]}}}, "then": {"required": ["call_id"]}}
  ]
}`
