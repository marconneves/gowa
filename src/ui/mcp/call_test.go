package mcp

import (
	"context"
	"errors"
	"testing"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubCallService struct {
	domainCall.ICallUsecase
	called  string
	request any
	err     error
}

func (s *stubCallService) ListCallLogs(_ context.Context, r domainCall.ListCallLogsRequest) (domainCall.ListCallLogsResponse, error) {
	s.called, s.request = "logs", r
	return domainCall.ListCallLogsResponse{}, s.err
}
func (s *stubCallService) RejectCall(_ context.Context, callerJID, callID string) error {
	s.called, s.request = "reject", [2]string{callerJID, callID}
	return s.err
}
func (s *stubCallService) StartCall(_ context.Context, r domainCall.StartCallRequest) (domainCall.CallInfo, error) {
	s.called, s.request = "start", r
	return domainCall.CallInfo{CallID: "C1", State: "calling", Video: r.Video}, s.err
}
func (s *stubCallService) AnswerCall(_ context.Context, id string) (domainCall.CallInfo, error) {
	s.called, s.request = "answer", id
	return domainCall.CallInfo{CallID: id, State: "accepted"}, s.err
}
func (s *stubCallService) RejectLiveCall(_ context.Context, id string) (domainCall.CallInfo, error) {
	s.called, s.request = "reject_live", id
	return domainCall.CallInfo{CallID: id, State: "ended"}, s.err
}
func (s *stubCallService) GetActiveCall(context.Context) (*domainCall.CallInfo, error) {
	s.called = "active"
	return nil, s.err
}
func (s *stubCallService) GetCall(_ context.Context, id string) (domainCall.CallInfo, error) {
	s.called, s.request = "get", id
	return domainCall.CallInfo{CallID: id}, s.err
}
func (s *stubCallService) EndCall(_ context.Context, id string) (domainCall.CallInfo, error) {
	s.called, s.request = "end", id
	return domainCall.CallInfo{CallID: id, State: "ended"}, s.err
}
func (s *stubCallService) GetCallRecording(_ context.Context, id string) (domainCall.CallRecording, error) {
	s.called, s.request = "recording", id
	return domainCall.CallRecording{Path: "/x/" + id + ".wav", Filename: id + ".wav"}, s.err
}

func TestHandleCallDispatch(t *testing.T) {
	for _, tc := range []struct {
		args   map[string]any
		called string
		want   any
	}{
		{map[string]any{"action": "logs", "chat_jid": "628123", "limit": float64(10)}, "logs",
			domainCall.ListCallLogsRequest{ChatJID: "628123@s.whatsapp.net", Limit: 10}},
		{map[string]any{"action": "reject", "caller_jid": "628123@s.whatsapp.net", "call_id": "X"}, "reject",
			[2]string{"628123@s.whatsapp.net", "X"}},
		{map[string]any{"action": "start", "phone": "628123", "video": true}, "start",
			domainCall.StartCallRequest{Phone: "628123", Video: true}},
		{map[string]any{"action": "reject", "call_id": "LIVE1"}, "reject_live", "LIVE1"},
		{map[string]any{"action": "answer", "call_id": "LIVE1"}, "answer", "LIVE1"},
		{map[string]any{"action": "active"}, "active", nil},
		{map[string]any{"action": "get", "call_id": "C1"}, "get", "C1"},
		{map[string]any{"action": "end", "call_id": "C1"}, "end", "C1"},
		{map[string]any{"action": "recording", "call_id": "C1"}, "recording", "C1"},
	} {
		svc := &stubCallService{}
		res, err := InitMcpCall(svc, &stubResolver{}).handleCall(deviceCtx(), callReq(tc.args))
		require.NoError(t, err)
		assert.False(t, res.IsError, tc.args["action"])
		assert.Equal(t, tc.called, svc.called, tc.args["action"])
		assert.Equal(t, tc.want, svc.request, tc.args["action"])
		assert.NotNil(t, res.StructuredContent)
	}
}

func TestHandleCallErrors(t *testing.T) {
	svc := &stubCallService{err: errors.New("calls are disabled (set WHATSAPP_CALL_AUDIO=true and restart)")}
	res, err := InitMcpCall(svc, &stubResolver{}).handleCall(deviceCtx(), callReq(map[string]any{"action": "start", "phone": "628123"}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
	assert.Contains(t, resultText(t, res), "WHATSAPP_CALL_AUDIO")

	res, err = InitMcpCall(svc, &stubResolver{}).handleCall(deviceCtx(), callReq(map[string]any{"action": "nope"}))
	require.NoError(t, err)
	assert.True(t, res.IsError)
}
