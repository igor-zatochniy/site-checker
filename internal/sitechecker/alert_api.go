package sitechecker

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"
)

type testAlertResult struct {
	Channel   string `json:"channel"`
	Delivered bool   `json:"delivered"`
	Error     string `json:"error,omitempty"`
}

// sendTestAlert answers the question "will I really get a message?" before an
// outage does. It sends directly, without the outbox, to report the result.
func (h *APIHandler) sendTestAlert(w http.ResponseWriter, r *http.Request) {
	channels := h.alerts.Get()
	if len(channels) == 0 {
		writeAPIError(w, http.StatusConflict, "alerts_disabled", "no alert channel is configured")
		return
	}
	now := time.Now().UTC()
	results := make([]testAlertResult, 0, len(channels))
	for _, channel := range slices.Sorted(maps.Keys(channels)) {
		result := testAlertResult{Channel: channel, Delivered: true}
		if err := channels.Send(r.Context(), AlertOutboxEvent{
			IdempotencyKey: newID("test"),
			Channel:        channel,
			Payload:        AlertPayload{EventType: alertEventTest, CheckedAt: now},
		}); err != nil {
			result.Delivered, result.Error = false, err.Error()
			h.logger.Warn("Test alert failed", "channel", channel, "error", err)
		}
		results = append(results, result)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

type telegramSettingsInput struct {
	Token  string `json:"token"`
	ChatID string `json:"chat_id"`
}

func (h *APIHandler) connectTelegram(w http.ResponseWriter, r *http.Request) {
	if !h.alertsEditable(w) {
		return
	}
	var input telegramSettingsInput
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	err := h.alertSettings.ConnectTelegram(r.Context(), strings.TrimSpace(input.Token), strings.TrimSpace(input.ChatID))
	switch {
	case errors.Is(err, errInvalidTelegramSettings):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_telegram_settings", err.Error())
	case err != nil:
		h.logger.Warn("Telegram is not connected", "error", err)
		writeAPIError(w, http.StatusBadGateway, "telegram_failed", err.Error())
	default:
		h.getSettings(w, r)
	}
}

func (h *APIHandler) disconnectTelegram(w http.ResponseWriter, r *http.Request) {
	if !h.alertsEditable(w) {
		return
	}
	if err := h.alertSettings.DisconnectTelegram(); err != nil {
		h.logger.Error("Failed to disconnect Telegram", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", "the settings were not saved")
		return
	}
	h.getSettings(w, r)
}

func (h *APIHandler) alertsEditable(w http.ResponseWriter) bool {
	if h.alertSettings == nil {
		writeAPIError(w, http.StatusConflict, "alerts_not_editable", "alert channels are set in the environment of this installation")
		return false
	}
	return true
}

// findTelegramChats saves people the hardest step of connecting a bot: reading
// their chat ID out of raw JSON. The token goes to Telegram and nowhere else.
func (h *APIHandler) findTelegramChats(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Token string `json:"token"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	token := strings.TrimSpace(input.Token)
	if !telegramTokenPattern.MatchString(token) {
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_token", "the token must look like 123456789:AAE...")
		return
	}
	if h.telegram == nil {
		writeAPIError(w, http.StatusBadGateway, "telegram_unreachable", "Telegram is not available")
		return
	}
	bot, chats, err := h.telegram.Chats(r.Context(), token)
	var refused *AlertDeliveryError
	switch {
	case errors.As(err, &refused) && (refused.StatusCode == http.StatusUnauthorized || refused.StatusCode == http.StatusNotFound):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_token", "Telegram does not know this token")
	case errors.As(err, &refused):
		h.logger.Warn("Telegram refused to list chats", "error", err)
		writeAPIError(w, http.StatusBadGateway, "telegram_refused", refused.Error())
	case err != nil:
		h.logger.Warn("Telegram is not reachable", "error", err)
		writeAPIError(w, http.StatusBadGateway, "telegram_unreachable", "the server could not reach Telegram")
	default:
		writeJSON(w, http.StatusOK, map[string]any{"bot": bot, "chats": chats})
	}
}
