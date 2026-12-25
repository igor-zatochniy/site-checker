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
	Telegram *storedTelegram `json:"telegram,omitempty"`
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
	apply  func(cfg Config)
}

// loadAlertSettings adds the saved Telegram settings to the configuration.
// Environment variables win, because someone set them on purpose.
func loadAlertSettings(cfg Config) (Config, error) {
	if cfg.TelegramBotToken != "" {
		return cfg, nil
	}
	content, err := os.ReadFile(filepath.Join(cfg.DataDir, settingsFileName))
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	var settings storedSettings
	if err := json.Unmarshal(content, &settings); err != nil {
		return cfg, fmt.Errorf("read %s: %w", settingsFileName, err)
	}
	if telegram := settings.Telegram; telegram != nil && validTelegramSettings(telegram.BotToken, telegram.ChatID) {
		cfg.TelegramBotToken, cfg.TelegramChatID = telegram.BotToken, telegram.ChatID
	}
	return cfg, nil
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
	if err := sender.Send(ctx, AlertOutboxEvent{Payload: AlertPayload{EventType: alertEventTest, CheckedAt: time.Now().UTC()}}); err != nil {
		return err
	}
	return s.saveLocked(storedSettings{Telegram: &storedTelegram{BotToken: token, ChatID: chatID}})
}

func (s *AlertSettings) DisconnectTelegram() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveLocked(storedSettings{})
}

func (s *AlertSettings) saveLocked(settings storedSettings) error {
	content, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	if err := replaceFile(s.path, content); err != nil {
		return fmt.Errorf("save settings: %w", err)
	}
	s.cfg.TelegramBotToken, s.cfg.TelegramChatID = "", ""
	if settings.Telegram != nil {
		s.cfg.TelegramBotToken, s.cfg.TelegramChatID = settings.Telegram.BotToken, settings.Telegram.ChatID
	}
	s.apply(s.cfg)
	return nil
}
