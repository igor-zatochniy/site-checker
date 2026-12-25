package sitechecker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	telegramAPIBaseURL          = "https://api.telegram.org"
	maxTelegramResponseBytes    = 4 * 1024 * 1024
	telegramSameDayTimeDistance = 12 * time.Hour
)

var (
	telegramTokenPattern  = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]{20,}$`)
	telegramTagPattern    = regexp.MustCompile(`<[^>]*>`)
	telegramChatIDPattern = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z][A-Za-z0-9_]{3,})$`)
)

// TelegramClient calls the Bot API. The bot token is a part of each address, so
// no error from here includes the address.
type TelegramClient struct {
	baseURL   string
	userAgent string
	client    *http.Client
}

func NewTelegramClient(userAgent string, client *http.Client) *TelegramClient {
	return &TelegramClient{baseURL: telegramAPIBaseURL, userAgent: userAgent, client: withoutRedirects(client)}
}

type telegramResponse struct {
	OK          bool            `json:"ok"`
	Result      json.RawMessage `json:"result"`
	Description string          `json:"description"`
	Parameters  struct {
		MigrateToChatID int64 `json:"migrate_to_chat_id"`
		RetryAfter      int64 `json:"retry_after"`
	} `json:"parameters"`
}

func (c *TelegramClient) call(ctx context.Context, token, method string, input, result any) error {
	body, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("encode Telegram request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+token+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errors.New("create Telegram request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.client.Do(req)
	if err != nil {
		return fmt.Errorf("reach Telegram: %w", alertTransportCause(err))
	}
	defer resp.Body.Close()

	var answer telegramResponse
	decodeErr := json.NewDecoder(io.LimitReader(resp.Body, maxTelegramResponseBytes)).Decode(&answer)
	if resp.StatusCode != http.StatusOK || decodeErr != nil || !answer.OK {
		return &AlertDeliveryError{
			Channel:    alertChannelTelegram,
			StatusCode: resp.StatusCode,
			Reason:     telegramErrorReason(answer),
			Permanent:  isPermanentAlertStatus(resp.StatusCode),
			RetryAfter: parseRetryAfter(strconv.FormatInt(answer.Parameters.RetryAfter, 10), ""),
		}
	}
	if result == nil {
		return nil
	}
	if err := json.Unmarshal(answer.Result, result); err != nil {
		return fmt.Errorf("decode Telegram answer: %w", err)
	}
	return nil
}

// TelegramSender delivers alert events as chat messages from a bot.
type TelegramSender struct {
	*TelegramClient
	token    string
	chatID   string
	panelURL string
}

func NewTelegramSender(token, chatID, panelURL string, client *TelegramClient) *TelegramSender {
	return &TelegramSender{TelegramClient: client, token: token, chatID: chatID, panelURL: panelURL}
}

type telegramMessage struct {
	ChatID             string              `json:"chat_id"`
	Text               string              `json:"text"`
	ParseMode          string              `json:"parse_mode,omitempty"`
	LinkPreviewOptions telegramLinkPreview `json:"link_preview_options"`
}

type telegramLinkPreview struct {
	IsDisabled bool `json:"is_disabled"`
}

func (s *TelegramSender) Send(ctx context.Context, event AlertOutboxEvent) error {
	message := telegramMessage{
		ChatID:             s.chatID,
		Text:               telegramText(event.Payload, s.panelURL),
		ParseMode:          "HTML",
		LinkPreviewOptions: telegramLinkPreview{IsDisabled: true},
	}
	err := s.call(ctx, s.token, "sendMessage", message, nil)
	var refused *AlertDeliveryError
	if errors.As(err, &refused) && strings.Contains(refused.Reason, "can't parse entities") {
		// Plain words are better than no message at all.
		message.Text, message.ParseMode = html.UnescapeString(telegramTagPattern.ReplaceAllString(message.Text, "")), ""
		return s.call(ctx, s.token, "sendMessage", message, nil)
	}
	return err
}

// TelegramChat is a chat that wrote to the bot or added it.
type TelegramChat struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

// Chats names the bot and the chats that it saw during the last day, newest
// first. Reading them does not mark them as read for other programs.
func (c *TelegramClient) Chats(ctx context.Context, token string) (string, []TelegramChat, error) {
	var bot struct {
		Username string `json:"username"`
	}
	if err := c.call(ctx, token, "getMe", struct{}{}, &bot); err != nil {
		return "", nil, err
	}
	// Each update has an ID and one object, whose name tells the kind.
	var updates []map[string]json.RawMessage
	if err := c.call(ctx, token, "getUpdates", map[string]int{"limit": 100}, &updates); err != nil {
		return "", nil, err
	}
	chats := []TelegramChat{}
	for _, update := range slices.Backward(updates) {
		for _, content := range update {
			var event struct {
				Chat struct {
					ID        int64  `json:"id"`
					Type      string `json:"type"`
					Title     string `json:"title"`
					FirstName string `json:"first_name"`
					LastName  string `json:"last_name"`
				} `json:"chat"`
			}
			if json.Unmarshal(content, &event) != nil || event.Chat.ID == 0 {
				continue
			}
			chat := TelegramChat{
				ID:   strconv.FormatInt(event.Chat.ID, 10),
				Name: cmp.Or(event.Chat.Title, strings.TrimSpace(event.Chat.FirstName+" "+event.Chat.LastName)),
				Type: event.Chat.Type,
			}
			if !slices.ContainsFunc(chats, func(known TelegramChat) bool { return known.ID == chat.ID }) {
				chats = append(chats, chat)
			}
		}
	}
	return bot.Username, chats, nil
}

func telegramErrorReason(answer telegramResponse) string {
	if newID := answer.Parameters.MigrateToChatID; newID != 0 {
		return fmt.Sprintf("the group has a new ID, set TELEGRAM_CHAT_ID to %d", newID)
	}
	return answer.Description
}

// telegramText writes the message a person reads on a phone, often at night:
// what happened first, then since when and why.
func telegramText(payload AlertPayload, panelURL string) string {
	name := html.EscapeString(siteName(payload.URL))
	var lines []string
	link := ""
	switch payload.EventType {
	case alertEventTest:
		return "✅ <b>Site Checker is connected</b>\nMessages about your sites will arrive in this chat."
	case alertEventIncidentRecovery:
		link = "Show the history"
		lines = []string{
			fmt.Sprintf("🟢 <b>%s is back up</b>", name),
			fmt.Sprintf("It was down for %s, since %s.", spokenDuration(payload.ResolvedAt.Sub(payload.StartedAt)), telegramTime(payload.StartedAt, payload.ResolvedAt)),
		}
	default:
		link = "See what happened"
		state := "is down"
		if payload.AlertNumber > 1 {
			state = "is still down"
		}
		checks := "1 failed check"
		if payload.ConsecutiveFailures != 1 {
			checks = fmt.Sprintf("%d checks in a row", payload.ConsecutiveFailures)
		}
		lines = []string{
			fmt.Sprintf("🔴 <b>%s %s</b>", name, state),
			fmt.Sprintf("%s since %s, %s.", failureReason(payload.Error, payload.StatusCode), telegramTime(payload.StartedAt, payload.CheckedAt), checks),
		}
	}
	if panelURL != "" {
		lines = append(lines, fmt.Sprintf(`<a href="%s/sites/%s">%s</a>`, html.EscapeString(panelURL), html.EscapeString(payload.MonitorID), link))
	}
	return strings.Join(lines, "\n")
}

// telegramTime lets Telegram show the time in the reader's own time zone. Old
// apps show the text inside the tag, which therefore names its zone.
func telegramTime(moment, reference time.Time) string {
	format, layout := "t", "15:04 UTC"
	if reference.Sub(moment) > telegramSameDayTimeDistance {
		format, layout = "Dt", "2 January, 15:04 UTC"
	}
	return fmt.Sprintf(`<tg-time unix="%d" format="%s">%s</tg-time>`, moment.Unix(), format, moment.UTC().Format(layout))
}

func siteName(rawURL string) string {
	name := strings.TrimPrefix(strings.TrimPrefix(rawURL, "https://"), "http://")
	return strings.TrimSuffix(name, "/")
}

var failureReasons = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`(?i)deadline exceeded|timeout|timed out`), "No answer"},
	{regexp.MustCompile(`(?i)no such host|server misbehaving|lookup `), "Domain not found"},
	{regexp.MustCompile(`(?i)x509|certificate|tls:`), "Certificate problem"},
	{regexp.MustCompile(`(?i)connection refused`), "Connection refused"},
	{regexp.MustCompile(`(?i)connection reset|\bEOF\b|broken pipe`), "Connection dropped"},
	{regexp.MustCompile(`(?i)stopped after \d+ redirects`), "Too many redirects"},
}

// failureReason turns a technical error into the words that the panel uses.
func failureReason(lastError string, statusCode int) string {
	if statusCode != 0 {
		return fmt.Sprintf("Status %d", statusCode)
	}
	for _, reason := range failureReasons {
		if reason.pattern.MatchString(lastError) {
			return reason.text
		}
	}
	return "Request failed"
}

func spokenDuration(span time.Duration) string {
	minutes := int(span.Round(time.Minute) / time.Minute)
	switch {
	case span < time.Minute:
		return "less than a minute"
	case minutes < 60:
		return countOf(minutes, "minute")
	case span < 48*time.Hour:
		if minutes%60 == 0 {
			return countOf(minutes/60, "hour")
		}
		return fmt.Sprintf("%d h %d min", minutes/60, minutes%60)
	default:
		return countOf(int(span.Round(24*time.Hour)/(24*time.Hour)), "day")
	}
}

func countOf(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", count, unit)
}
