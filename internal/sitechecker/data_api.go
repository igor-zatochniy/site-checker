package sitechecker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	largestCopyFile = 512 << 20
	// The usual limits fit short questions, not a file over a slow connection.
	copyTransferTime = 10 * time.Minute
)

// SetDataKeeper lets the panel save and load copies of the data.
func (h *APIHandler) SetDataKeeper(keeper *DataKeeper, daily *DailyCopies) {
	h.keeper, h.dailyCopies = keeper, daily
}

// SetHeartbeat lets the panel connect a service that watches this server.
func (h *APIHandler) SetHeartbeat(heartbeat *Heartbeat) {
	h.heartbeat = heartbeat
}

func (h *APIHandler) copiesSupported(w http.ResponseWriter) bool {
	if h.keeper == nil {
		writeAPIError(w, http.StatusConflict, "copies_unsupported", "this installation keeps its data in PostgreSQL, copy the database instead")
		return false
	}
	return true
}

func (h *APIHandler) exportData(w http.ResponseWriter, r *http.Request) {
	if !h.copiesSupported(w) {
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	if utf8.RuneCountInString(strings.TrimSpace(input.Password)) < minCopyPasswordLength {
		writeAPIError(w, http.StatusUnprocessableEntity, "weak_password", "the password must have at least "+strconv.Itoa(minCopyPasswordLength)+" characters")
		return
	}
	if !h.keeper.busy.TryLock() {
		writeAPIError(w, http.StatusConflict, "copy_busy", errCopyBusy.Error())
		return
	}
	now := time.Now()
	// The whole copy first: an error in the middle must not look like a file.
	var content bytes.Buffer
	err := h.keeper.Write(&content, input.Password, "", now)
	h.keeper.busy.Unlock()
	if err != nil {
		h.logger.Error("Failed to make a copy of the data", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "copy_failed", "the copy was not made")
		return
	}
	_ = http.NewResponseController(w).SetWriteDeadline(now.Add(copyTransferTime))
	header := w.Header()
	header.Set("Content-Type", "application/octet-stream")
	header.Set("Content-Length", strconv.Itoa(content.Len()))
	header.Set("Content-Disposition", `attachment; filename="`+copyNamePrefix+now.Format(time.DateOnly)+copyExtension+`"`)
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	_, _ = content.WriteTo(w)
}

// importData reads a form with the password first and the file after it, so
// that the file goes straight into its folder.
func (h *APIHandler) importData(w http.ResponseWriter, r *http.Request) {
	if !h.copiesSupported(w) {
		return
	}
	controller, deadline := http.NewResponseController(w), time.Now().Add(copyTransferTime)
	_ = controller.SetReadDeadline(deadline)
	_ = controller.SetWriteDeadline(deadline)
	r.Body = http.MaxBytesReader(w, r.Body, largestCopyFile)

	refuse := func(err error) {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_form", "the request must be a form with password and file, in this order", err)
	}
	form, err := r.MultipartReader()
	if err != nil {
		refuse(err)
		return
	}
	field, err := form.NextPart()
	if err != nil || field.FormName() != "password" {
		refuse(err)
		return
	}
	password, err := io.ReadAll(io.LimitReader(field, 1024))
	if err != nil {
		refuse(err)
		return
	}
	file, err := form.NextPart()
	if err != nil || file.FormName() != "file" {
		refuse(err)
		return
	}
	about, err := h.keeper.Import(file, string(password))
	var tooLarge *http.MaxBytesError
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, about)
	case errors.As(err, &tooLarge):
		h.writeRequestError(w, r, http.StatusRequestEntityTooLarge, "copy_too_large", "the file is larger than any copy of Site Checker", err)
	case errors.Is(err, errCopyBusy):
		writeAPIError(w, http.StatusConflict, "copy_busy", errCopyBusy.Error())
	case errors.Is(err, errNotACopy):
		writeAPIError(w, http.StatusUnprocessableEntity, "not_a_copy", errNotACopy.Error())
	case errors.Is(err, errWrongPassword):
		writeAPIError(w, http.StatusUnprocessableEntity, "wrong_password", errWrongPassword.Error())
	case errors.Is(err, errNewerCopy):
		writeAPIError(w, http.StatusUnprocessableEntity, "newer_copy", errNewerCopy.Error())
	case errors.Is(err, errDamagedCopy):
		h.writeRequestError(w, r, http.StatusUnprocessableEntity, "damaged_copy", errDamagedCopy.Error(), err)
	default:
		h.logger.Error("Failed to load a copy of the data", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "import_failed", "the copy was not loaded, the sites are the same as before")
	}
}

func (h *APIHandler) heartbeatSupported(w http.ResponseWriter) bool {
	if h.heartbeat == nil {
		writeAPIError(w, http.StatusConflict, "heartbeat_unsupported", "only a server with its own files sends signals")
		return false
	}
	return true
}

func (h *APIHandler) connectHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !h.heartbeatSupported(w) {
		return
	}
	var input struct {
		URL string `json:"url"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	switch err := h.heartbeat.Connect(r.Context(), strings.TrimSpace(input.URL)); {
	case errors.Is(err, errInvalidHeartbeat):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_heartbeat", err.Error())
	case errors.Is(err, errSettingsNotSaved):
		h.logger.Error("Failed to save the address for signals", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", errSettingsNotSaved.Error())
	case err != nil:
		h.logger.Warn("The first signal did not arrive", "error", err)
		writeAPIError(w, http.StatusBadGateway, "heartbeat_failed", err.Error())
	default:
		h.getSettings(w, r)
	}
}

func (h *APIHandler) disconnectHeartbeat(w http.ResponseWriter, r *http.Request) {
	if !h.heartbeatSupported(w) {
		return
	}
	if err := h.heartbeat.Disconnect(); err != nil {
		h.logger.Error("Failed to remove the address for signals", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", errSettingsNotSaved.Error())
		return
	}
	h.getSettings(w, r)
}

// tellAboutCopy says in Telegram, if it is connected, why there is no copy of
// the data today.
func (h *APIHandler) tellAboutCopy(ctx context.Context, reason string) error {
	sender := h.telegramSender()
	if sender == nil {
		return nil
	}
	return sender.sendWords(ctx, telegramCard{text: html.EscapeString(fmt.Sprintf(sender.writer().copyMissing, reason))})
}

// telegramSender is nil if Telegram is not connected.
func (h *APIHandler) telegramSender() *TelegramSender {
	sender, _ := h.alerts.Get()[alertChannelTelegram].(*TelegramSender)
	return sender
}
