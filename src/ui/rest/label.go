package rest

import (
	"net/url"
	"strings"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/infrastructure/whatsapp"
	"github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/utils"
	"github.com/gofiber/fiber/v3"
)

// Label serves the WhatsApp Business label writes and the label lookups per
// chat and message. Listing labels, a label's chats, and resync are user
// routes (GET /user/my/labels, GET /user/my/labels/:label_id/chats,
// POST /user/my/labels/sync).
type Label struct {
	Service domainLabel.ILabelUsecase
}

func InitRestLabel(app fiber.Router, service domainLabel.ILabelUsecase) Label {
	rest := Label{Service: service}
	app.Post("/user/my/labels", rest.CreateLabel)
	app.Post("/user/my/labels/:label_id/update", rest.UpdateLabel)
	app.Post("/user/my/labels/:label_id/delete", rest.DeleteLabel)
	app.Get("/user/my/labels/:label_id/messages", rest.LabelMessages)
	app.Get("/chat/:chat_jid/labels", rest.ChatLabels)
	app.Post("/chat/:chat_jid/label", rest.LabelChat)
	app.Get("/message/:message_id/labels", rest.MessageLabels)
	app.Post("/message/:message_id/label", rest.LabelMessage)
	return rest
}

func badRequest(c fiber.Ctx, message string) error {
	return c.Status(fiber.StatusBadRequest).JSON(utils.ResponseData{
		Status:  fiber.StatusBadRequest,
		Code:    "BAD_REQUEST",
		Message: message,
	})
}

func labelIDParam(c fiber.Ctx) string {
	decoded, err := url.PathUnescape(c.Params("label_id"))
	if err != nil {
		return strings.Clone(c.Params("label_id"))
	}
	return strings.Clone(decoded)
}

func (controller *Label) CreateLabel(c fiber.Ctx) error {
	var request domainLabel.CreateLabelRequest
	if err := c.Bind().Body(&request); err != nil {
		return badRequest(c, "Invalid request body")
	}

	response, err := controller.Service.CreateLabel(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Label created",
		Results: response,
	})
}

func (controller *Label) UpdateLabel(c fiber.Ctx) error {
	var request domainLabel.UpdateLabelRequest
	if err := c.Bind().Body(&request); err != nil {
		return badRequest(c, "Invalid request body")
	}
	request.LabelID = labelIDParam(c)

	response, err := controller.Service.UpdateLabel(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Label updated",
		Results: response,
	})
}

func (controller *Label) DeleteLabel(c fiber.Ctx) error {
	request := domainLabel.DeleteLabelRequest{LabelID: labelIDParam(c)}

	response, err := controller.Service.DeleteLabel(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Label deleted",
		Results: response,
	})
}

func (controller *Label) LabelMessages(c fiber.Ctx) error {
	request := domainLabel.LabelMessagesRequest{LabelID: labelIDParam(c)}

	response, err := controller.Service.LabelMessages(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Success get label messages",
		Results: response,
	})
}

func (controller *Label) ChatLabels(c fiber.Ctx) error {
	chatJID, err := chatJIDParam(c)
	if err != nil {
		return badRequest(c, "invalid chat_jid path parameter: "+err.Error())
	}

	response, err := controller.Service.ChatLabels(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), domainLabel.ChatLabelsRequest{ChatJID: chatJID})
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Success get chat labels",
		Results: response,
	})
}

func (controller *Label) LabelChat(c fiber.Ctx) error {
	var request domainLabel.ChatLabelRequest
	if err := c.Bind().Body(&request); err != nil {
		return badRequest(c, "Invalid request body")
	}
	chatJID, err := chatJIDParam(c)
	if err != nil {
		return badRequest(c, "invalid chat_jid path parameter: "+err.Error())
	}
	request.ChatJID = chatJID

	response, err := controller.Service.LabelChat(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	message := "Label removed from chat"
	if response.Labeled {
		message = "Label added to chat"
	}
	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: message,
		Results: response,
	})
}

func (controller *Label) MessageLabels(c fiber.Ctx) error {
	request := domainLabel.MessageLabelsRequest{
		MessageID: strings.Clone(c.Params("message_id")),
		Phone:     strings.Clone(c.Query("phone")),
	}

	response, err := controller.Service.MessageLabels(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: "Success get message labels",
		Results: response,
	})
}

func (controller *Label) LabelMessage(c fiber.Ctx) error {
	var request domainLabel.MessageLabelRequest
	if err := c.Bind().Body(&request); err != nil {
		return badRequest(c, "Invalid request body")
	}
	request.MessageID = strings.Clone(c.Params("message_id"))

	response, err := controller.Service.LabelMessage(whatsapp.ContextWithDevice(c.Context(), getDeviceFromCtx(c)), request)
	utils.PanicIfNeeded(err)

	message := "Label removed from message"
	if response.Labeled {
		message = "Label added to message"
	}
	return c.JSON(utils.ResponseData{
		Status:  200,
		Code:    "SUCCESS",
		Message: message,
		Results: response,
	})
}
