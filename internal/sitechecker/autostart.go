package sitechecker

import "net/http"

// backgroundArgument starts the program without opening the panel. Windows
// adds it when a person turns on the computer.
const backgroundArgument = "--background"

// autostart decides whether the program starts together with the computer.
type autostart interface {
	Enabled() bool
	Set(enabled bool) error
}

// SetAutostart lets the panel change the setting. Without it the panel does
// not offer one.
func (h *APIHandler) SetAutostart(start autostart) {
	h.autostart = start
}

func (h *APIHandler) changeAutostart(w http.ResponseWriter, r *http.Request) {
	if h.autostart == nil {
		writeAPIError(w, http.StatusConflict, "autostart_unsupported", "this installation does not decide when it starts")
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	if err := h.autostart.Set(input.Enabled); err != nil {
		h.logger.Error("Failed to save the setting about the start", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", "the settings were not saved")
		return
	}
	h.getSettings(w, r)
}
