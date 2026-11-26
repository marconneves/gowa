package validations

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	domainLabel "github.com/aldinokemal/go-whatsapp-web-multidevice/domains/label"
	pkgError "github.com/aldinokemal/go-whatsapp-web-multidevice/pkg/error"
	validation "github.com/go-ozzo/ozzo-validation/v4"
)

// maxLabelNameLength bounds label names; the WhatsApp Business app limits
// them well below this, so it only rejects clearly invalid input.
const maxLabelNameLength = 100

func validateLabelColor(color *int32) error {
	if color == nil {
		return nil
	}
	if *color < 0 || *color > domainLabel.MaxColor {
		return pkgError.ValidationError(fmt.Sprintf("color: must be a palette index between 0 and %d", domainLabel.MaxColor))
	}
	return nil
}

func validateLabelName(name string) error {
	if strings.TrimSpace(name) == "" {
		return pkgError.ValidationError("name: cannot be blank")
	}
	if utf8.RuneCountInString(name) > maxLabelNameLength {
		return pkgError.ValidationError(fmt.Sprintf("name: must be at most %d characters", maxLabelNameLength))
	}
	return nil
}

func validateLabelID(labelID string) error {
	err := validation.Validate(strings.TrimSpace(labelID), validation.Required)
	if err != nil {
		return pkgError.ValidationError("label_id: " + err.Error())
	}
	return nil
}

func ValidateCreateLabel(_ context.Context, request *domainLabel.CreateLabelRequest) error {
	request.Name = strings.TrimSpace(request.Name)
	if err := validateLabelName(request.Name); err != nil {
		return err
	}
	if request.Color == nil {
		return pkgError.ValidationError("color: cannot be blank")
	}
	return validateLabelColor(request.Color)
}

func ValidateUpdateLabel(_ context.Context, request *domainLabel.UpdateLabelRequest) error {
	request.LabelID = strings.TrimSpace(request.LabelID)
	if err := validateLabelID(request.LabelID); err != nil {
		return err
	}
	if request.Name == nil && request.Color == nil {
		return pkgError.ValidationError("name or color is required")
	}
	if request.Name != nil {
		trimmed := strings.TrimSpace(*request.Name)
		request.Name = &trimmed
		if err := validateLabelName(trimmed); err != nil {
			return err
		}
	}
	return validateLabelColor(request.Color)
}

func ValidateDeleteLabel(_ context.Context, request *domainLabel.DeleteLabelRequest) error {
	request.LabelID = strings.TrimSpace(request.LabelID)
	return validateLabelID(request.LabelID)
}

func ValidateChatLabel(_ context.Context, request *domainLabel.ChatLabelRequest) error {
	request.LabelID = strings.TrimSpace(request.LabelID)
	request.ChatJID = strings.TrimSpace(request.ChatJID)
	if request.ChatJID == "" {
		return pkgError.ValidationError("chat_jid: cannot be blank")
	}
	if err := validateLabelID(request.LabelID); err != nil {
		return err
	}
	if request.Labeled == nil {
		return pkgError.ValidationError("labeled: cannot be blank (true to add the label, false to remove it)")
	}
	return nil
}

func ValidateChatLabels(_ context.Context, request *domainLabel.ChatLabelsRequest) error {
	request.ChatJID = strings.TrimSpace(request.ChatJID)
	if request.ChatJID == "" {
		return pkgError.ValidationError("chat_jid: cannot be blank")
	}
	return nil
}

func ValidateMessageLabel(_ context.Context, request *domainLabel.MessageLabelRequest) error {
	request.LabelID = strings.TrimSpace(request.LabelID)
	request.MessageID = strings.TrimSpace(request.MessageID)
	request.Phone = strings.TrimSpace(request.Phone)
	if request.MessageID == "" {
		return pkgError.ValidationError("message_id: cannot be blank")
	}
	if request.Phone == "" {
		return pkgError.ValidationError("phone: cannot be blank")
	}
	if err := validateLabelID(request.LabelID); err != nil {
		return err
	}
	if request.Labeled == nil {
		return pkgError.ValidationError("labeled: cannot be blank (true to add the label, false to remove it)")
	}
	return nil
}

func ValidateMessageLabels(_ context.Context, request *domainLabel.MessageLabelsRequest) error {
	request.MessageID = strings.TrimSpace(request.MessageID)
	request.Phone = strings.TrimSpace(request.Phone)
	if request.MessageID == "" {
		return pkgError.ValidationError("message_id: cannot be blank")
	}
	if request.Phone == "" {
		return pkgError.ValidationError("phone: cannot be blank")
	}
	return nil
}

func ValidateLabelMessages(_ context.Context, request *domainLabel.LabelMessagesRequest) error {
	request.LabelID = strings.TrimSpace(request.LabelID)
	return validateLabelID(request.LabelID)
}
