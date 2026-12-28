package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const settingsFileName = "settings.json"

var errInvalidTelegramSettings = errors.New("the bot token or the chat ID is malformed")

type storedSettings struct {
	Telegram  *storedTelegram  `json:"telegram,omitempty"`
	Heartbeat *storedHeartbeat `json:"heartbeat,omitempty"`
	Reports   *storedReports   `json:"reports,omitempty"`
	Bot       *storedBot       `json:"bot,omitempty"`
	KeepAwake bool             `json:"keep_awake,omitempty"`
	// IconShown means that the person knows where the program is without a window.
	IconShown bool `json:"icon_shown,omitempty"`
}

type storedTelegram struct {
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
}

// AlertSettings connects Telegram from the panel. It works with file storage,
// where the program runs for one person and there is no .env file to edit.
type AlertSettings struct {
	mu     sync.Mutex
	path   string
	cfg    Config
	client *http.Client
	bot    *BotSettings
	apply  func(cfg Config)
}

// loadAlertSettings adds the saved Telegram settings to the configuration.
// Environment variables win, because someone set them on purpose.
func loadAlertSettings(cfg Config) (Config, error) {
	if cfg.TelegramBotToken != "" {
		return cfg, nil
	}
	settings, err := readSettings(filepath.Join(cfg.DataDir, settingsFileName))
	if err != nil {
		return cfg, err
	}
	if telegram := settings.Telegram; telegram != nil && validTelegramSettings(telegram.BotToken, telegram.ChatID) {
		cfg.TelegramBotToken, cfg.TelegramChatID = telegram.BotToken, telegram.ChatID
	}
	return cfg, nil
}

func readSettings(path string) (storedSettings, error) {
	var settings storedSettings
	content, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return settings, nil
	}
	if err != nil {
		return settings, err
	}
	if err := json.Unmarshal(content, &settings); err != nil {
		return settings, fmt.Errorf("read %s: %w", settingsFileName, err)
	}
	return settings, nil
}

func validTelegramSettings(token, chatID string) bool {
	return telegramTokenPattern.MatchString(token) && telegramChatIDPattern.MatchString(chatID)
}

// ConnectTelegram sends a message first and saves the settings only if it
// arrives, so "connected" always means that messages work.
func (s *AlertSettings) ConnectTelegram(ctx context.Context, token, chatID string) error {
	if !validTelegramSettings(token, chatID) {
		return errInvalidTelegramSettings
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	sender := NewTelegramSender(token, chatID, s.cfg.PanelURL, NewTelegramClient(s.cfg.UserAgent, s.client))
	sender.settings = s.bot
	if err := sender.Send(ctx, AlertOutboxEvent{Payload: AlertPayload{EventType: alertEventTest, CheckedAt: time.Now().UTC()}}); err != nil {
		return err
	}
	return s.saveLocked(&storedTelegram{BotToken: token, ChatID: chatID})
}

func (s *AlertSettings) DisconnectTelegram() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(nil)
}

func (s *AlertSettings) saveLocked(telegram *storedTelegram) error {
	if err := changeSettings(s.path, func(settings *storedSettings) { settings.Telegram = telegram }); err != nil {
		return err
	}
	s.useLocked(telegram)
	return nil
}

// reload reads the settings again after something else changed the file. The
// bot from the environment stays, as it does at the start.
func (s *AlertSettings) reload() error {
	if envString("TELEGRAM_BOT_TOKEN", "") != "" {
		return nil
	}
	settings, err := readSettings(s.path)
	if err != nil {
		return err
	}
	telegram := settings.Telegram
	if telegram != nil && !validTelegramSettings(telegram.BotToken, telegram.ChatID) {
		return errInvalidTelegramSettings
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.useLocked(telegram)
	return nil
}

func (s *AlertSettings) useLocked(telegram *storedTelegram) {
	s.cfg.TelegramBotToken, s.cfg.TelegramChatID = "", ""
	if telegram != nil {
		s.cfg.TelegramBotToken, s.cfg.TelegramChatID = telegram.BotToken, telegram.ChatID
	}
	s.apply(s.cfg)
}

var settingsFile sync.Mutex

// changeSettings keeps the settings that the change does not touch.
func changeSettings(path string, change func(settings *storedSettings)) error {
	settingsFile.Lock()
	defer settingsFile.Unlock()
	settings, err := readSettings(path)
	if err != nil {
		return err
	}
	change(&settings)
	content, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(path, content); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	return nil
}
