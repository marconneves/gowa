package rest

import (
	"errors"
	"strings"

	domainCall "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/call"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/livecall"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"github.com/gofiber/fiber/v3"
)

type Call struct {
	Service domainCall.ICallUsecase
}

func InitRestCall(app fiber.Router, service domainCall.ICallUsecase) Call {
	rest := Call{Service: service}
	app.Post("/call/reject", rest.RejectCall)
	app.Get("/call/logs", rest.ListCallLogs)
	// Live calls (WHATSAPP_CALL_AUDIO): static paths before /call/:call_id.
	app.Get("/call/active", rest.ActiveCall)
	app.Post("/call/start", rest.StartCall)
	app.Get("/call/:call_id/recording", rest.CallRecording)
	app.Post("/call/:call_id/end", rest.EndCall)
	app.Post("/call/:call_id/answer", rest.AnswerCall)
	app.Post("/call/:call_id/reject", rest.RejectLiveCall)
	app.Post("/call/:call_id/video", rest.SetCallVideo)
	app.Post("/call/:call_id/media", rest.ConnectCallMedia)
	app.Get("/call/:call_id", rest.GetCall)
	return rest
}

func (controller *Call) RejectCall(c fiber.Ctx) error {
	var request domainCall.RejectCallRequest
	err := c.Bind().Body(&request)
	utils.PanicIfNeeded(err)

	err = controller.Service.RejectCall(
		whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)),
		request.CallerJID,
		request.CallID,
	)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Call rejected successfully",
		Results: nil,
	})
}

func (controller *Call) ListCallLogs(c fiber.Ctx) error {
	var request domainCall.ListCallLogsRequest

	err := c.Bind().Query(&request)
	if err != nil {
		err = pkgError.ValidationError(err.Error())
	}
	utils.PanicIfNeeded(err)

	response, err := controller.Service.ListCallLogs(
		whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)),
		request,
	)
	utils.PanicIfNeeded(err)

	c.Set("Cache-Control", "no-store")
	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Success get call logs",
		Results: response,
	})
}

// liveCallError maps live-call errors to HTTP statuses; other errors keep the global
// error handler's mapping.
func liveCallError(c fiber.Ctx, err error) error {
	status, code := 0, ""
	switch {
	case errors.Is(err, livecall.ErrDisabled), errors.Is(err, livecall.ErrNotAttached):
		status, code = fiber.StatusNotImplemented, "CALL_DISABLED"
	case errors.Is(err, livecall.ErrNotLoggedIn):
		status, code = fiber.StatusServiceUnavailable, "DEVICE_NOT_READY"
	case errors.Is(err, livecall.ErrBusy):
		status, code = fiber.StatusConflict, "DEVICE_BUSY"
	case errors.Is(err, livecall.ErrNotFound):
		status, code = fiber.StatusNotFound, "CALL_NOT_FOUND"
	case errors.Is(err, livecall.ErrEnded), errors.Is(err, livecall.ErrState):
		status, code = fiber.StatusConflict, "CALL_STATE_CONFLICT"
	case errors.Is(err, livecall.ErrInvalidICE):
		status, code = fiber.StatusBadRequest, "ICE_CONFIG_INVALID"
	case errors.Is(err, livecall.ErrRelayUnavailable):
		status, code = fiber.StatusBadGateway, "ICE_RELAY_UNAVAILABLE"
	}
	if status == 0 {
		utils.PanicIfNeeded(err)
		return nil
	}
	return c.Status(status).JSON(utils.ResponseData{Status: status, Code: code, Message: err.Error()})
}

func (controller *Call) liveCtx(c fiber.Ctx) fiber.Ctx {
	c.SetContext(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)))
	c.Set("Cache-Control", "no-store")
	return c
}

func (controller *Call) StartCall(c fiber.Ctx) error {
	var request domainCall.StartCallRequest
	if err := c.Bind().Body(&request); err != nil {
		utils.PanicIfNeeded(pkgError.ValidationError(err.Error()))
	}
	c = controller.liveCtx(c)
	info, err := controller.Service.StartCall(c.Context(), request)
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call placed", Results: info})
}

func (controller *Call) ActiveCall(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	info, err := controller.Service.GetActiveCall(c.Context())
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Active call", Results: info})
}

func (controller *Call) GetCall(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	info, err := controller.Service.GetCall(c.Context(), c.Params("call_id"))
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call", Results: info})
}

func (controller *Call) EndCall(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	info, err := controller.Service.EndCall(c.Context(), c.Params("call_id"))
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call ended", Results: info})
}

func (controller *Call) AnswerCall(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	info, err := controller.Service.AnswerCall(c.Context(), c.Params("call_id"))
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call answered", Results: info})
}

func (controller *Call) RejectLiveCall(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	info, err := controller.Service.RejectLiveCall(c.Context(), c.Params("call_id"))
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call declined", Results: info})
}

func (controller *Call) SetCallVideo(c fiber.Ctx) error {
	var request domainCall.SetCallVideoRequest
	if err := c.Bind().Body(&request); err != nil {
		utils.PanicIfNeeded(pkgError.ValidationError(err.Error()))
	}
	c = controller.liveCtx(c)
	info, err := controller.Service.SetCallVideo(c.Context(), c.Params("call_id"), request)
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "Call video updated", Results: info})
}

func (controller *Call) ConnectCallMedia(c fiber.Ctx) error {
	var request domainCall.CallMediaRequest
	if err := c.Bind().Body(&request); err != nil {
		utils.PanicIfNeeded(pkgError.ValidationError(err.Error()))
	}
	c = controller.liveCtx(c)
	answer, err := controller.Service.ConnectCallMedia(c.Context(), c.Params("call_id"), request)
	if err != nil {
		return liveCallError(c, err)
	}
	return c.JSON(utils.ResponseData{Status: 200, Code: "SUCCESS", Message: "WebRTC answer", Results: answer})
}

// CallRecording serves the 16 kHz 16-bit stereo WAV (left = operator, right = other
// party), or a mono mix with ?channels=mono.
func (controller *Call) CallRecording(c fiber.Ctx) error {
	c = controller.liveCtx(c)
	rec, err := controller.Service.GetCallRecording(c.Context(), c.Params("call_id"))
	if err != nil {
		return liveCallError(c, err)
	}
	c.Type("wav")
	if strings.EqualFold(c.Query("channels"), "mono") {
		c.Attachment(strings.TrimSuffix(rec.Filename, ".wav") + "-mono.wav")
		return livecall.WriteMonoMix(c.Response().BodyWriter(), rec.Path)
	}
	c.Attachment(rec.Filename)
	return c.SendFile(rec.Path)
}
