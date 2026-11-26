package rest

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/ui/rest/middleware"
	"github.com/gofiber/fiber/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type labelWriteServiceStub struct {
	call    string
	device  *whatsapp.DeviceInstance
	request any
	err     error
}

func (s *labelWriteServiceStub) record(ctx context.Context, call string, request any) {
	s.call, s.request = call, request
	s.device, _ = whatsapp.DeviceFromContext(ctx)
}

func (s *labelWriteServiceStub) CreateLabel(ctx context.Context, r domainLabel.CreateLabelRequest) (domainLabel.Label, error) {
	s.record(ctx, "create", r)
	return domainLabel.Label{LabelID: "13", Name: r.Name, Color: *r.Color}, s.err
}
func (s *labelWriteServiceStub) UpdateLabel(ctx context.Context, r domainLabel.UpdateLabelRequest) (domainLabel.Label, error) {
	s.record(ctx, "update", r)
	return domainLabel.Label{LabelID: r.LabelID}, s.err
}
func (s *labelWriteServiceStub) DeleteLabel(ctx context.Context, r domainLabel.DeleteLabelRequest) (domainLabel.DeleteLabelResponse, error) {
	s.record(ctx, "delete", r)
	return domainLabel.DeleteLabelResponse{LabelID: r.LabelID, Deleted: true}, s.err
}
func (s *labelWriteServiceStub) LabelChat(ctx context.Context, r domainLabel.ChatLabelRequest) (domainLabel.ChatLabelResponse, error) {
	s.record(ctx, "label_chat", r)
	return domainLabel.ChatLabelResponse{ChatJID: r.ChatJID, LabelID: r.LabelID, Labeled: r.Labeled != nil && *r.Labeled}, s.err
}
func (s *labelWriteServiceStub) ChatLabels(ctx context.Context, r domainLabel.ChatLabelsRequest) (domainLabel.ChatLabelsResponse, error) {
	s.record(ctx, "chat_labels", r)
	return domainLabel.ChatLabelsResponse{ChatJID: r.ChatJID, Data: []domainLabel.Label{}}, s.err
}
func (s *labelWriteServiceStub) LabelMessage(ctx context.Context, r domainLabel.MessageLabelRequest) (domainLabel.MessageLabelResponse, error) {
	s.record(ctx, "label_message", r)
	return domainLabel.MessageLabelResponse{MessageID: r.MessageID, LabelID: r.LabelID, Labeled: r.Labeled != nil && *r.Labeled}, s.err
}
func (s *labelWriteServiceStub) MessageLabels(ctx context.Context, r domainLabel.MessageLabelsRequest) (domainLabel.MessageLabelsResponse, error) {
	s.record(ctx, "message_labels", r)
	return domainLabel.MessageLabelsResponse{MessageID: r.MessageID, Data: []domainLabel.Label{}}, s.err
}
func (s *labelWriteServiceStub) LabelMessages(ctx context.Context, r domainLabel.LabelMessagesRequest) (domainLabel.LabelMessagesResponse, error) {
	s.record(ctx, "label_messages", r)
	return domainLabel.LabelMessagesResponse{LabelID: r.LabelID, Data: []domainLabel.LabelMessage{}}, s.err
}

func newLabelTestApp(service domainLabel.ILabelUsecase, device *whatsapp.DeviceInstance) *fiber.App {
	app := fiber.New()
	app.Use(middleware.Recovery())
	app.Use(func(c fiber.Ctx) error {
		c.Locals("device", device)
		return c.Next()
	})
	InitRestLabel(app, service)
	return app
}

func doLabelRequest(t *testing.T, app *fiber.App, method, path, body string) (int, string) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := app.Test(req)
	require.NoError(t, err)
	raw, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(raw)
}

func TestLabelRoutesParseRequestsAndUseTheRequestDevice(t *testing.T) {
	device := whatsapp.NewDeviceInstance("device-a", nil, nil)
	service := &labelWriteServiceStub{}
	app := newLabelTestApp(service, device)

	for _, tc := range []struct {
		method, path, body, call string
		want                     any
	}{
		{http.MethodPost, "/user/my/labels", `{"name":"VIP","color":3}`, "create",
			domainLabel.CreateLabelRequest{Name: "VIP", Color: int32Ptr(3)}},
		{http.MethodPost, "/user/my/labels/5/update", `{"color":0}`, "update",
			domainLabel.UpdateLabelRequest{LabelID: "5", Color: int32Ptr(0)}},
		{http.MethodPost, "/user/my/labels/5/delete", "", "delete", domainLabel.DeleteLabelRequest{LabelID: "5"}},
		{http.MethodGet, "/user/my/labels/5/messages", "", "label_messages", domainLabel.LabelMessagesRequest{LabelID: "5"}},
		{http.MethodGet, "/chat/123456789012345%40lid/labels", "", "chat_labels", domainLabel.ChatLabelsRequest{ChatJID: "123456789012345@lid"}},
		{http.MethodPost, "/chat/628123456789@s.whatsapp.net/label", `{"label_id":"5","labeled":false}`, "label_chat",
			domainLabel.ChatLabelRequest{ChatJID: "628123456789@s.whatsapp.net", LabelID: "5", Labeled: boolPtr(false)}},
		{http.MethodGet, "/message/3EB0AA/labels?phone=628123456789", "", "message_labels",
			domainLabel.MessageLabelsRequest{MessageID: "3EB0AA", Phone: "628123456789"}},
		{http.MethodPost, "/message/3EB0AA/label", `{"phone":"628123456789","label_id":"5","labeled":true}`, "label_message",
			domainLabel.MessageLabelRequest{MessageID: "3EB0AA", Phone: "628123456789", LabelID: "5", Labeled: boolPtr(true)}},
	} {
		service.call, service.device, service.request = "", nil, nil
		status, body := doLabelRequest(t, app, tc.method, tc.path, tc.body)
		require.Equal(t, http.StatusOK, status, "%s %s: %s", tc.method, tc.path, body)
		assert.Equal(t, tc.call, service.call, tc.path)
		assert.Same(t, device, service.device, tc.path)
		assert.Equal(t, tc.want, service.request, tc.path)

		var envelope struct {
			Code string `json:"code"`
		}
		require.NoError(t, json.Unmarshal([]byte(body), &envelope))
		assert.Equal(t, "SUCCESS", envelope.Code)
	}
}

func TestLabelRoutesMapErrors(t *testing.T) {
	service := &labelWriteServiceStub{}
	app := newLabelTestApp(service, whatsapp.NewDeviceInstance("device-a", nil, nil))

	service.err = pkgError.ErrLabelNotFound
	status, body := doLabelRequest(t, app, http.MethodPost, "/user/my/labels/77/delete", "")
	assert.Equal(t, http.StatusNotFound, status, body)
	assert.Contains(t, body, "NOT_FOUND")

	service.err = pkgError.ErrNotBusinessAccount
	status, body = doLabelRequest(t, app, http.MethodPost, "/user/my/labels", `{"name":"VIP","color":1}`)
	assert.Equal(t, http.StatusForbidden, status, body)
	assert.Contains(t, body, "NOT_BUSINESS_ACCOUNT")

	service.err = pkgError.ValidationError("color: must be a palette index between 0 and 19")
	status, body = doLabelRequest(t, app, http.MethodPost, "/user/my/labels", `{"name":"VIP","color":1}`)
	assert.Equal(t, http.StatusBadRequest, status, body)

	service.err = nil
	status, _ = doLabelRequest(t, app, http.MethodPost, "/chat/628123@s.whatsapp.net/label", `{not json`)
	assert.Equal(t, http.StatusBadRequest, status)
}

func int32Ptr(v int32) *int32 { return &v }
func boolPtr(v bool) *bool    { return &v }
