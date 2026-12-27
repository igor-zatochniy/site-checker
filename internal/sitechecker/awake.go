package sitechecker

import (
	"context"
	"log/slog"
	"net/http"
	"sync/atomic"
	"time"
)

const awakeLookEvery = 30 * time.Second

// computerPower is the part of the operating system that decides about sleep.
type computerPower interface {
	// PluggedIn is false only if the computer surely runs on its battery.
	PluggedIn() bool
	StayAwake(stay bool) error
}

// KeepAwake stops the computer from falling asleep by itself while there is
// something to check. It never drains a battery.
type KeepAwake struct {
	path     string
	power    computerPower
	watching func() bool
	logger   *slog.Logger
	enabled  atomic.Bool
	changed  chan struct{}
}

func NewKeepAwake(path string, power computerPower, watching func() bool, logger *slog.Logger) *KeepAwake {
	keeper := &KeepAwake{path: path, power: power, watching: watching, logger: logger, changed: make(chan struct{}, 1)}
	settings, err := readSettings(path)
	if err != nil {
		logger.Warn("The setting about sleep cannot be read", "error", err)
	}
	keeper.enabled.Store(settings.KeepAwake)
	return keeper
}

func (k *KeepAwake) Enabled() bool {
	return k.enabled.Load()
}

func (k *KeepAwake) Set(enabled bool) error {
	if err := changeSettings(k.path, func(settings *storedSettings) { settings.KeepAwake = enabled }); err != nil {
		return err
	}
	k.enabled.Store(enabled)
	nudge(k.changed)
	return nil
}

func (k *KeepAwake) Run(ctx context.Context) {
	ticker := time.NewTicker(awakeLookEvery)
	defer ticker.Stop()
	awake := false
	apply := func(wanted bool) {
		if wanted == awake {
			return
		}
		if err := k.power.StayAwake(wanted); err != nil {
			k.logger.Warn("Failed to change how the computer sleeps", "awake", wanted, "error", err)
			return
		}
		awake = wanted
	}
	defer func() { apply(false) }()
	for {
		apply(k.Enabled() && k.power.PluggedIn() && k.watching())
		select {
		case <-ctx.Done():
			return
		case <-k.changed:
		case <-ticker.C:
		}
	}
}

// SetKeepAwake lets the panel change the setting. Without it the panel does
// not offer one.
func (h *APIHandler) SetKeepAwake(keeper *KeepAwake) {
	h.keepAwake = keeper
}

func (h *APIHandler) changeKeepAwake(w http.ResponseWriter, r *http.Request) {
	if h.keepAwake == nil {
		writeAPIError(w, http.StatusConflict, "keep_awake_unsupported", "this installation does not decide how the computer sleeps")
		return
	}
	var input struct {
		Enabled bool `json:"enabled"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	if err := h.keepAwake.Set(input.Enabled); err != nil {
		h.logger.Error("Failed to save the setting about sleep", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", "the settings were not saved")
		return
	}
	h.getSettings(w, r)
}
