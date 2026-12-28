package sitechecker

import (
	"errors"
	"net/http"
	"regexp"
	"slices"
	"sync"
	"time"
)

// morningTimes are on the buttons of the bot. The API takes any time.
var morningTimes = []string{"07:00", "08:00", "09:00", "10:00"}

var (
	morningTimePattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):[0-5][0-9]$`)

	errBotLanguage = errors.New("language must be en or uk")
	errMorningTime = errors.New("morning must be a time such as 09:00, or empty")
	errBotFixed    = errors.New("the bot is set in the environment of this installation")
)

// storedBot is how the bot talks and when it writes by itself.
type storedBot struct {
	Language string `json:"language,omitempty"`
	// Morning is the time of the daily message. Empty means that there is none.
	Morning string `json:"morning,omitempty"`
	// MorningSent is the last day with such a message.
	MorningSent string `json:"morning_sent,omitempty"`
}

// BotStatus is what the panel shows.
type BotStatus struct {
	Language string `json:"language"`
	Morning  string `json:"morning"`
	// Editable is false if the environment of the program decides.
	Editable bool `json:"editable"`
}

// BotSettings are shared by everything that writes to Telegram. Without a file
// they stay as the environment says.
type BotSettings struct {
	path string
	zone *time.Location

	mu     sync.Mutex
	stored storedBot
}

// NewBotSettings reads the file, if there is one. The language of the
// environment counts until somebody chooses another one.
func NewBotSettings(path, language string) (*BotSettings, error) {
	settings := &BotSettings{path: path, zone: time.Local, stored: storedBot{Language: language}}
	if path == "" {
		return settings, nil
	}
	return settings, settings.reload()
}

func (b *BotSettings) reload() error {
	if b == nil || b.path == "" {
		return nil
	}
	settings, err := readSettings(b.path)
	if err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if stored := settings.Bot; stored != nil {
		if stored.Language == "" {
			stored.Language = b.stored.Language
		}
		b.stored = *stored
	}
	return nil
}

func (b *BotSettings) language() *botLanguage {
	return botLanguageOf(b.Status().Language)
}

func (b *BotSettings) Status() BotStatus {
	if b == nil {
		return BotStatus{Language: botLanguages[0].Code}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return BotStatus{Language: botLanguageOf(b.stored.Language).Code, Morning: b.stored.Morning, Editable: b.path != ""}
}

// Choose saves new settings. A morning message that would be due already today
// waits for tomorrow.
func (b *BotSettings) Choose(language, morning string, now time.Time) error {
	if b == nil || b.path == "" {
		return errBotFixed
	}
	if !slices.ContainsFunc(botLanguages, func(known *botLanguage) bool { return known.Code == language }) {
		return errBotLanguage
	}
	if morning != "" && !morningTimePattern.MatchString(morning) {
		return errMorningTime
	}
	return b.change(func(stored *storedBot) {
		now := now.In(b.zone)
		if morning != stored.Morning && morning != "" && now.Format("15:04") >= morning {
			stored.MorningSent = now.Format(time.DateOnly)
		}
		stored.Language, stored.Morning = language, morning
	})
}

// change saves first, so that the bot never forgets what it said.
func (b *BotSettings) change(change func(stored *storedBot)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	next := b.stored
	change(&next)
	if err := changeSettings(b.path, func(settings *storedSettings) { settings.Bot = &next }); err != nil {
		return err
	}
	b.stored = next
	return nil
}

// morningDue tells whether the daily message should go out now. After a night
// without power it still comes, but not in the afternoon.
func (b *BotSettings) morningDue(now time.Time) bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now = now.In(b.zone)
	if b.path == "" || b.stored.Morning == "" || b.stored.MorningSent == now.Format(time.DateOnly) {
		return false
	}
	clock, err := time.ParseInLocation(time.DateOnly+" 15:04", now.Format(time.DateOnly)+" "+b.stored.Morning, b.zone)
	return err == nil && !now.Before(clock) && now.Sub(clock) < morningPatience
}

func (b *BotSettings) morningSent(now time.Time) error {
	return b.change(func(stored *storedBot) { stored.MorningSent = now.In(b.zone).Format(time.DateOnly) })
}

// SetBotSettings lets the panel change how the bot talks.
func (h *APIHandler) SetBotSettings(settings *BotSettings) {
	h.botSettings = settings
}

func (h *APIHandler) changeBot(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Language string `json:"language"`
		Morning  string `json:"morning"`
	}
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	err := h.botSettings.Choose(input.Language, input.Morning, time.Now())
	switch {
	case errors.Is(err, errBotFixed):
		writeAPIError(w, http.StatusConflict, "alerts_not_editable", err.Error())
	case errors.Is(err, errBotLanguage), errors.Is(err, errMorningTime):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_bot_settings", err.Error())
	case err != nil:
		h.logger.Error("Failed to save the settings of the bot", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", "the settings were not saved")
	default:
		h.getSettings(w, r)
	}
}
