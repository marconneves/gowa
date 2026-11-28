package rest

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/livecall"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"github.com/gofiber/fiber/v3"
)

// EXPERIMENTAL outbound voice-call POC (meowcaller). Routes are registered by
// InitRestCall after the stable /call/reject and /call/logs routes.

//go:embed call_poc.html
var callPocHTML string

type startCallRequest struct {
	Phone string `json:"phone" form:"phone"`
}

type webrtcOfferRequest struct {
	SDP string `json:"sdp" form:"sdp"`
}

func registerCallAudioRoutes(app fiber.Router) {
	app.Get("/call/poc", callPocPage)
	app.Post("/call/start", startCall)
	app.Get("/call/:id/recording", callRecording)
	app.Post("/call/:id/end", endCall)
	app.Post("/call/:id/webrtc", callWebRTC)
	app.Get("/call/:id", getCall)
}

func callPocPage(c fiber.Ctx) error {
	c.Set("Cache-Control", "no-store")
	c.Type("html", "utf-8")
	return c.SendString(callPocHTML)
}

func callAudioError(c fiber.Ctx, err error) error {
	status := fiber.StatusInternalServerError
	code := "CALL_ERROR"
	switch {
	case errors.Is(err, livecall.ErrDisabled), errors.Is(err, livecall.ErrNotAttached):
		status, code = fiber.StatusNotImplemented, "CALL_AUDIO_DISABLED"
	case errors.Is(err, livecall.ErrNotLoggedIn):
		status, code = fiber.StatusServiceUnavailable, "DEVICE_NOT_READY"
	case errors.Is(err, livecall.ErrBusy):
		status, code = fiber.StatusConflict, "DEVICE_BUSY"
	case errors.Is(err, livecall.ErrNotFound):
		status, code = fiber.StatusNotFound, "CALL_NOT_FOUND"
	case errors.Is(err, livecall.ErrEnded), errors.Is(err, livecall.ErrHasBrowser):
		status, code = fiber.StatusConflict, "CALL_STATE_CONFLICT"
	}
	return c.Status(status).JSON(utils.ResponseData{Status: status, Code: code, Message: err.Error()})
}

// sessionForRequest returns the call only when it belongs to the request's device.
func sessionForRequest(c fiber.Ctx) (*livecall.Session, error) {
	s := livecall.Get(c.Params("id"))
	if s == nil {
		return nil, livecall.ErrNotFound
	}
	device := getDeviceFromCtx(c)
	if device == nil || device.GetClient() == nil || device.GetClient().Store == nil || device.GetClient().Store.ID == nil ||
		device.GetClient().Store.ID.ToNonAD().String() != s.DeviceID() {
		return nil, livecall.ErrNotFound
	}
	return s, nil
}

func startCall(c fiber.Ctx) error {
	var req startCallRequest
	if err := c.Bind().Body(&req); err != nil {
		return c.Status(fiber.StatusBadRequest).JSON(utils.ResponseData{Status: 400, Code: "VALIDATION_ERROR", Message: err.Error()})
	}
	phone := strings.TrimSpace(req.Phone)
	if phone == "" {
		return c.Status(fiber.StatusBadRequest).JSON(utils.ResponseData{Status: 400, Code: "VALIDATION_ERROR", Message: "phone is required"})
	}
	device := getDeviceFromCtx(c)
	if device == nil || device.GetClient() == nil {
		return callAudioError(c, livecall.ErrNotLoggedIn)
	}
	snap, err := livecall.Start(c.Context(), device.GetClient(), phone)
	if err != nil {
		return callAudioError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call placed", Results: snap})
}

func getCall(c fiber.Ctx) error {
	s, err := sessionForRequest(c)
	if err != nil {
		return callAudioError(c, err)
	}
	c.Set("Cache-Control", "no-store")
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call state", Results: s.Snapshot()})
}

func endCall(c fiber.Ctx) error {
	s, err := sessionForRequest(c)
	if err != nil {
		return callAudioError(c, err)
	}
	snap, err := livecall.End(c.Params("id"))
	if err != nil && !errors.Is(err, livecall.ErrEnded) {
		return callAudioError(c, err)
	}
	if snap == nil {
		snap = s.Snapshot()
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call ended", Results: snap})
}

func callWebRTC(c fiber.Ctx) error {
	if _, err := sessionForRequest(c); err != nil {
		return callAudioError(c, err)
	}
	var req webrtcOfferRequest
	if err := c.Bind().Body(&req); err != nil || strings.TrimSpace(req.SDP) == "" {
		return c.Status(fiber.StatusBadRequest).JSON(utils.ResponseData{Status: 400, Code: "VALIDATION_ERROR", Message: "sdp offer is required"})
	}
	answer, err := livecall.ConnectBrowser(c.Context(), c.Params("id"), req.SDP)
	if err != nil {
		return callAudioError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "WebRTC answer", Results: map[string]string{"type": "answer", "sdp": answer}})
}

// callRecording serves the call recording: a 16 kHz 16-bit stereo WAV (left = seller,
// right = lead) by default, or a mono mix with ?channels=mono.
func callRecording(c fiber.Ctx) error {
	s, err := sessionForRequest(c)
	if err != nil {
		return callAudioError(c, err)
	}
	snap := s.Snapshot()
	if snap.State != livecall.StateEnded {
		return callAudioError(c, fmt.Errorf("%w: recording is available after the call ends", livecall.ErrEnded))
	}
	path := livecall.RecordingPath(snap.CallID)
	if path == "" {
		return callAudioError(c, livecall.ErrNotFound)
	}
	if _, err := os.Stat(path); err != nil {
		return callAudioError(c, livecall.ErrNotFound)
	}
	c.Set("Cache-Control", "no-store")
	c.Type("wav")
	if strings.EqualFold(c.Query("channels"), "mono") {
		c.Attachment(snap.CallID + "-mono.wav")
		return livecall.WriteMonoMix(c.Response().BodyWriter(), path)
	}
	c.Attachment(snap.CallID + ".wav")
	return c.SendFile(path)
}
