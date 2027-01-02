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
	"maps"
	"mime/multipart"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	telegramAPIBaseURL          = "https://api.telegram.org"
	maxTelegramResponseBytes    = 4 * 1024 * 1024
	telegramSameDayTimeDistance = 12 * time.Hour
	telegramChecksTimeout       = time.Second

	telegramPictureSites = 8
	telegramOpenLines    = 8
)

var (
	telegramTokenPattern  = regexp.MustCompile(`^[0-9]+:[A-Za-z0-9_-]{20,}$`)
	telegramTagPattern    = regexp.MustCompile(`<[^>]*>`)
	telegramFormatRefusal = regexp.MustCompile(`(?i)can't parse|button|reply markup|url`)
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
	return c.post(ctx, token, method, "application/json", bytes.NewReader(body), result)
}

type telegramFile struct {
	field, name string
	content     []byte
}

func (c *TelegramClient) upload(ctx context.Context, token, method string, fields map[string]string, file telegramFile) error {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	for _, name := range slices.Sorted(maps.Keys(fields)) {
		if err := form.WriteField(name, fields[name]); err != nil {
			return fmt.Errorf("encode Telegram request: %w", err)
		}
	}
	part, err := form.CreateFormFile(file.field, file.name)
	if err != nil {
		return fmt.Errorf("encode Telegram request: %w", err)
	}
	if _, err := part.Write(file.content); err != nil {
		return fmt.Errorf("encode Telegram request: %w", err)
	}
	if err := form.Close(); err != nil {
		return fmt.Errorf("encode Telegram request: %w", err)
	}
	return c.post(ctx, token, method, form.FormDataContentType(), &body, nil)
}

func (c *TelegramClient) post(ctx context.Context, token, method, contentType string, body io.Reader, result any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/bot"+token+"/"+method, body)
	if err != nil {
		return errors.New("create Telegram request")
	}
	req.Header.Set("Content-Type", contentType)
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
	// Monitors gives the pictures their checks. Without it they show only words.
	monitors *MonitorService
	// Settings say how the bot talks. Without them it talks English.
	settings *BotSettings
	// Listens is true while the bot reads what people press. A button that
	// nobody answers must not appear.
	listens atomic.Bool
}

func NewTelegramSender(token, chatID, panelURL string, client *TelegramClient) *TelegramSender {
	return &TelegramSender{TelegramClient: client, token: token, chatID: chatID, panelURL: panelURL}
}

// telegramCard is one message: a picture in the colours of the panel, the
// words, and buttons under them.
type telegramCard struct {
	banner telegramBanner
	// Language is for the word on the picture.
	language string
	// Count is how many sites the picture names, if there are several.
	count  int
	checks []CheckPoint
	text   string
	// Rows are the buttons of a menu.
	rows [][]telegramButton
	// Each action has a row of its own above the other buttons.
	actions []telegramButton
	buttons []telegramButton
	silent  bool
}

func (c telegramCard) keyboard() *telegramKeyboard {
	rows := slices.Clone(c.rows)
	for _, action := range c.actions {
		rows = append(rows, []telegramButton{action})
	}
	if len(c.buttons) > 0 {
		rows = append(rows, c.buttons)
	}
	if rows == nil {
		return nil
	}
	return &telegramKeyboard{Rows: rows}
}

type telegramButton struct {
	Text         string `json:"text"`
	URL          string `json:"url,omitempty"`
	CallbackData string `json:"callback_data,omitempty"`
	Style        string `json:"style,omitempty"`
	// CopyText puts the text on the clipboard of the reader.
	CopyText *telegramCopyText `json:"copy_text,omitempty"`
}

type telegramCopyText struct {
	Text string `json:"text"`
}

type telegramKeyboard struct {
	Rows [][]telegramButton `json:"inline_keyboard"`
}

type telegramMessage struct {
	ChatID             string              `json:"chat_id"`
	Text               string              `json:"text"`
	ParseMode          string              `json:"parse_mode,omitempty"`
	LinkPreviewOptions telegramLinkPreview `json:"link_preview_options"`
	ReplyMarkup        *telegramKeyboard   `json:"reply_markup,omitempty"`
	Silent             bool                `json:"disable_notification,omitempty"`
}

type telegramLinkPreview struct {
	IsDisabled bool `json:"is_disabled"`
}

// Send makes one message of all the events. It draws the picture on the first
// try only: a retry means that something went wrong, and then the words matter
// more.
func (s *TelegramSender) Send(ctx context.Context, events ...AlertOutboxEvent) error {
	if len(events) == 0 {
		return nil
	}
	payloads := make([]AlertPayload, len(events))
	monitorIDs := make([]string, 0, len(events))
	retry := false
	for index, event := range events {
		payloads[index] = event.Payload
		retry = retry || event.AttemptCount > 1
		if event.MonitorID != "" {
			monitorIDs = append(monitorIDs, event.MonitorID)
		}
	}
	writer := s.writer()
	writer.waiting = s.outagesToTake(ctx, payloads)
	card := writer.alertCard(payloads)
	if s.monitors != nil {
		card.text += writer.reminder(payloads, *s.monitors.alertPolicy.Load())
	}
	if retry {
		card.banner = ""
	} else if card.banner != "" {
		card.checks = s.latestChecks(ctx, monitorIDs)
	}
	return s.show(ctx, card)
}

// outagesToTake is how many outages "I am on it" takes: those of the message
// and the earlier ones that nobody took yet. The button says the number before
// anybody presses it.
func (s *TelegramSender) outagesToTake(ctx context.Context, payloads []AlertPayload) int {
	topic := payloads[0].topic()
	if s.monitors == nil || !s.listens.Load() || topic != alertTopicOutage && topic != alertTopicReminder {
		return len(payloads)
	}
	ctx, cancel := context.WithTimeout(ctx, telegramChecksTimeout)
	defer cancel()
	incidents, _, err := s.monitors.ListIncidents(ctx, incidentStatusOpen, 0, telegramStatusPage)
	if err != nil {
		return len(payloads)
	}
	sites := make(map[string]bool)
	for _, payload := range payloads {
		sites[payload.MonitorID] = true
	}
	earlier := 0
	for _, incident := range incidents {
		if incident.AlertCount > 0 && incident.AcknowledgedAt.IsZero() && !sites[incident.MonitorID] {
			earlier++
		}
	}
	return len(payloads) + earlier
}

// latestChecks returns the checks for a picture, oldest first. A message
// about an outage never waits long for them and never fails without them.
func (s *TelegramSender) latestChecks(ctx context.Context, monitorIDs []string) []CheckPoint {
	if s.monitors == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, telegramChecksTimeout)
	defer cancel()
	var points []CheckPoint
	for _, id := range monitorIDs[:min(len(monitorIDs), telegramPictureSites)] {
		records, _, err := s.monitors.ListChecks(ctx, id, 0, telegramBarCount)
		if err != nil {
			break
		}
		points = append(points, checkPoints(records)...)
	}
	slices.SortStableFunc(points, func(a, b CheckPoint) int { return a.CheckedAt.Compare(b.CheckedAt) })
	return points
}

func (s *TelegramSender) show(ctx context.Context, card telegramCard) error {
	if card.banner != "" {
		err := s.sendPicture(ctx, card)
		var refused *AlertDeliveryError
		if !errors.As(err, &refused) || (refused.StatusCode != http.StatusBadRequest && refused.StatusCode != http.StatusRequestEntityTooLarge) {
			return err
		}
		// Some groups do not allow pictures. Words are better than no message.
	}
	return s.sendWords(ctx, card)
}

func (s *TelegramSender) sendPicture(ctx context.Context, card telegramCard) error {
	picture, err := card.banner.draw(card.language, card.count, card.checks)
	if err != nil {
		return s.sendWords(ctx, card)
	}
	fields := map[string]string{"chat_id": s.chatID, "caption": card.text, "parse_mode": "HTML"}
	if card.silent {
		fields["disable_notification"] = "true"
	}
	if keyboard := card.keyboard(); keyboard != nil {
		encoded, err := json.Marshal(keyboard)
		if err != nil {
			return fmt.Errorf("encode Telegram buttons: %w", err)
		}
		fields["reply_markup"] = string(encoded)
	}
	return s.upload(ctx, s.token, "sendPhoto", fields, telegramFile{field: "photo", name: "site-checker.png", content: picture})
}

func (s *TelegramSender) sendWords(ctx context.Context, card telegramCard) error {
	message := telegramMessage{
		ChatID:             s.chatID,
		Text:               card.text,
		ParseMode:          "HTML",
		LinkPreviewOptions: telegramLinkPreview{IsDisabled: true},
		ReplyMarkup:        card.keyboard(),
		Silent:             card.silent,
	}
	err := s.call(ctx, s.token, "sendMessage", message, nil)
	var refused *AlertDeliveryError
	if errors.As(err, &refused) && refused.StatusCode == http.StatusBadRequest && telegramFormatRefusal.MatchString(refused.Reason) {
		// Plain words are better than no message at all.
		message.Text, message.ParseMode, message.ReplyMarkup = html.UnescapeString(telegramTagPattern.ReplaceAllString(message.Text, "")), "", nil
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

const telegramStyleMain = "primary"

// telegramWriter puts what happened into words and buttons.
type telegramWriter struct {
	*botLanguage
	panelURL string
	// Listens tells that the bot answers its buttons.
	listens bool
	// Waiting is how many outages nobody took yet.
	waiting int
	// Owner is the name of the client that has the site, if there is one.
	owner func(siteID string) string
}

func (s *TelegramSender) writer() telegramWriter {
	writer := telegramWriter{botLanguage: s.settings.language(), panelURL: s.panelURL, listens: s.listens.Load(), owner: func(string) string { return "" }}
	if s.monitors != nil && s.monitors.clients != nil {
		writer.owner = func(siteID string) string {
			client, _ := s.monitors.clients.Of(siteID)
			return client.Name
		}
	}
	return writer
}

// The words of a program about itself can hold anything, so they must not break
// the message.
func (w telegramWriter) reason(lastError string, statusCode int) string {
	return html.EscapeString(w.botLanguage.reason(lastError, statusCode))
}

func (w telegramWriter) failureOf(site MonitorOverview) string {
	return html.EscapeString(w.botLanguage.failureOf(site))
}

// whySince says what is wrong. Looks for a signal are not checks that anybody
// would count.
func (w telegramWriter) whySince(address, reason, since string, failures int) string {
	if isSignal(address) {
		return fmt.Sprintf(w.sinceAll, capitalized(reason), since)
	}
	return fmt.Sprintf(w.since, reason, since, w.inARow(failures))
}

// ownerOf leaves out a client who is called like the site.
func (w telegramWriter) ownerOf(siteID, address string) string {
	name := w.owner(siteID)
	if strings.EqualFold(name, strings.TrimPrefix(siteName(address), "www.")) || strings.EqualFold(name, siteName(address)) {
		return ""
	}
	return html.EscapeString(name)
}

// alertCard writes the message a person reads on a phone, often at night: what
// happened first, then since when and why. All events are about the same thing.
func (w telegramWriter) alertCard(events []AlertPayload) telegramCard {
	if events[0].EventType == alertEventTest {
		return w.welcomeCard()
	}
	if events[0].topic().warning() {
		return w.warningCard(events)
	}
	var card telegramCard
	single := len(events) == 1
	if single {
		card = w.siteAlert(events[0])
	} else {
		card = w.groupAlert(events)
		if w.listens {
			card.buttons = append(card.buttons, telegramButton{Text: w.sites, CallbackData: telegramCommandStatus})
		}
		if w.panelURL != "" {
			card.addLink(w.panel, w.panelURL)
		}
	}
	card.language = w.Code
	if w.listens {
		site := !isSignal(events[0].URL)
		if events[0].topic() != alertTopicRecovery {
			take := telegramButton{Text: w.take, CallbackData: telegramCommandTake}
			if outages := max(w.waiting, len(events)); outages > 1 {
				take.Text += ": " + w.count(outages, w.siteForms)
			}
			card.actions = append(card.actions, take)
			if single && site {
				card.actions = append(card.actions, telegramButton{Text: w.check, CallbackData: strings.Join([]string{telegramCommandCheck, events[0].MonitorID, telegramNewMessage}, ":")})
			}
		}
		note := telegramButton{Text: w.note, CallbackData: telegramCommandNote}
		if single {
			note.CallbackData += ":" + events[0].MonitorID
		}
		if site || !single {
			card.actions = append(card.actions, note)
		}
		if len(card.actions) > 0 {
			card.actions[0].Style = telegramStyleMain
		}
	} else if len(card.buttons) > 0 {
		card.buttons[0].Style = telegramStyleMain
	}
	return card
}

func (w telegramWriter) siteAlert(payload AlertPayload) telegramCard {
	name := html.EscapeString(siteName(payload.URL))
	var card telegramCard
	link := w.what
	if payload.topic() == alertTopicRecovery {
		link = w.history
		card.banner = telegramBannerUp
		card.text = fmt.Sprintf(w.back, name) + "\n" + fmt.Sprintf(w.wasDown, w.duration(payload.ResolvedAt.Sub(payload.StartedAt)), w.time(payload.StartedAt, payload.ResolvedAt), w.time(payload.ResolvedAt, payload.ResolvedAt))
	} else {
		card.banner, card.text = telegramBannerDown, fmt.Sprintf(w.down, name)
		if payload.topic() == alertTopicReminder {
			card.banner, card.text = telegramBannerStillDown, fmt.Sprintf(w.stillDown, name)
		}
		card.text += "\n"
		if payload.topic() == alertTopicReminder {
			card.text += w.downSoFar(payload.StartedAt, payload.CheckedAt)
		}
		card.text += w.whySince(payload.URL, w.reason(payload.Error, payload.StatusCode), w.time(payload.StartedAt, payload.CheckedAt), payload.ConsecutiveFailures)
		if payload.Error == errRobotCheck {
			card.text += "\n" + w.robot
		}
		if said := w.elsewhereWords(payload.Elsewhere); said != "" && payload.topic() == alertTopicOutage {
			card.text += "\n" + html.EscapeString(said)
		}
	}
	if owner := w.ownerOf(payload.MonitorID, payload.URL); owner != "" {
		card.text += "\n" + fmt.Sprintf(w.ownedBy, owner)
	}
	if w.panelURL != "" {
		card.addLink(link, w.panelURL+"/sites/"+url.PathEscape(payload.MonitorID))
	}
	if isPublicAddress(payload.URL) {
		card.addLink(w.site, payload.URL)
	}
	return card
}

// downSoFar says how long an outage lasts already. An outage without a
// duration, such as one from an older version, goes without it.
func (w telegramWriter) downSoFar(start, now time.Time) string {
	if start.IsZero() || now.Sub(start) < time.Minute {
		return ""
	}
	return fmt.Sprintf(w.downFor, w.duration(now.Sub(start).Truncate(time.Minute))) + " "
}

// groupAlert tells about several sites at once.
func (w telegramWriter) groupAlert(events []AlertPayload) telegramCard {
	events = slices.SortedFunc(slices.Values(events), func(a, b AlertPayload) int {
		return cmp.Compare(siteName(a.URL), siteName(b.URL))
	})
	first, last := events[0].StartedAt, events[0].StartedAt
	var now time.Time
	var longest time.Duration
	details := make([]string, len(events))
	owners := make([]string, len(events))
	for index, event := range events {
		if event.StartedAt.Before(first) {
			first = event.StartedAt
		}
		if event.StartedAt.After(last) {
			last = event.StartedAt
		}
		if event.topic() == alertTopicRecovery {
			down := event.ResolvedAt.Sub(event.StartedAt)
			longest, details[index] = max(longest, down), w.duration(down)
			now = event.ResolvedAt
		} else {
			details[index] = w.reason(event.Error, event.StatusCode)
			now = event.CheckedAt
		}
		owners[index] = w.ownerOf(event.MonitorID, event.URL)
	}
	differ := func(list []string) bool {
		return slices.ContainsFunc(list, func(item string) bool { return item != list[0] })
	}
	same := !differ(details)
	since := w.time(first, now)

	card := telegramCard{count: len(events)}
	if events[0].topic() == alertTopicRecovery {
		card.banner = telegramBannerUp
		card.text = w.manyUp(len(events)) + "\n"
		if same {
			card.text += fmt.Sprintf(w.wereDown, details[0], since)
		} else {
			card.text += fmt.Sprintf(w.longest, w.duration(longest), since)
		}
	} else {
		card.banner, card.text = telegramBannerDown, w.manyDown(len(events))+"\n"
		if events[0].topic() == alertTopicReminder {
			card.banner, card.text = telegramBannerStillDown, w.manyStillDown(len(events))+"\n"
		}
		// The time is that of the first outage. If the others began later, the
		// message says so.
		together := last.Sub(first) <= alertGatherTime
		reminds := events[0].topic() == alertTopicReminder
		switch {
		case same && together:
			if reminds {
				card.text += w.downSoFar(first, now)
			}
			card.text += fmt.Sprintf(w.sinceAll, details[0], since)
		default:
			if same {
				card.text += details[0] + ". "
			}
			if reminds && now.Sub(first) >= time.Minute {
				card.text += fmt.Sprintf(w.firstDownFor, w.duration(now.Sub(first).Truncate(time.Minute)), since)
			} else {
				card.text += fmt.Sprintf(w.sinceFirst, since)
			}
		}
		if !reminds && together {
			card.text += " " + w.oneServer
		}
	}
	oneOwner := owners[0] != "" && !differ(owners)
	if oneOwner {
		card.text += "\n" + fmt.Sprintf(w.ownedBy, owners[0])
	}
	lines := make([]string, len(events))
	for index, event := range events {
		lines[index] = html.EscapeString(shortSiteName(event.URL))
		if owners[index] != "" && !oneOwner {
			lines[index] += " (" + owners[index] + ")"
		}
		if !same {
			lines[index] += ": " + lowerFirst(details[index])
		}
	}
	card.text += "\n\n" + w.list(lines, telegramAlertLength-telegramLength(card.text))
	return card
}

// list fits as many lines as the message has room for.
func (w telegramWriter) list(lines []string, room int) string {
	shown := 0
	for ; shown < len(lines); shown++ {
		if room -= telegramLength(lines[shown]) + 1; room < 0 {
			break
		}
	}
	tag := "<blockquote>"
	if shown > telegramOpenLines {
		tag = "<blockquote expandable>"
	}
	list := tag + strings.Join(lines[:shown], "\n") + "</blockquote>"
	if more := len(lines) - shown; more > 0 {
		list += "\n" + fmt.Sprintf(w.more, more)
	}
	return list
}

// reminder tells a person at night how long it stays quiet, and what makes it
// quiet until the end of the outage.
func (w telegramWriter) reminder(events []AlertPayload, policy AlertPolicy) string {
	topic := events[0].topic()
	if policy.Cooldown == 0 || topic != alertTopicOutage && topic != alertTopicReminder {
		return ""
	}
	sent, text := events[0].AlertNumber, ""
	for _, event := range events {
		sent = min(sent, event.AlertNumber)
	}
	if topic == alertTopicReminder {
		text = "\n" + fmt.Sprintf(w.nextReminder, w.duration(policy.reminderPause(sent)))
	}
	if !w.listens {
		return text
	}
	if outages := max(w.waiting, len(events)); outages > 1 {
		return text + "\n" + w.takeStopsAll(outages)
	}
	return text + "\n" + w.takeStops
}

// addLink makes a button. Telegram refuses buttons that lead into a private
// network, so such an address becomes a link in the text.
func (c *telegramCard) addLink(text, address string) {
	if !isPublicAddress(address) {
		c.text += fmt.Sprintf("\n<a href=\"%s\">%s</a>", html.EscapeString(address), text)
		return
	}
	c.buttons = append(c.buttons, telegramButton{Text: text, URL: address})
}

func isPublicAddress(address string) bool {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return false
	}
	host := parsed.Hostname()
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsGlobalUnicast() && !ip.IsPrivate()
	}
	return strings.Contains(strings.Trim(host, "."), ".")
}

func siteName(rawURL string) string {
	if name, found := strings.CutPrefix(rawURL, signalScheme); found {
		return name
	}
	name := strings.TrimPrefix(strings.TrimPrefix(rawURL, "https://"), "http://")
	return strings.TrimSuffix(name, "/")
}

const (
	reasonStatus   = "Status"
	reasonNoAnswer = "No answer"
	reasonNoSignal = "No signal"
	reasonUnknown  = "Request failed"
)

var failureReasons = []struct {
	pattern *regexp.Regexp
	text    string
}{
	{regexp.MustCompile(`^` + errExpectedTextMissing), "Text not found"},
	{regexp.MustCompile(`^` + errRobotCheck), "Robot check"},
	{regexp.MustCompile(`^` + errNoSignal + `$`), reasonNoSignal},
	{regexp.MustCompile(`(?i)deadline exceeded|timeout|timed out`), reasonNoAnswer},
	{regexp.MustCompile(`(?i)no such host|server misbehaving|lookup `), "Domain not found"},
	{regexp.MustCompile(`(?i)x509|certificate|tls:`), "Certificate problem"},
	{regexp.MustCompile(`(?i)connection refused`), "Connection refused"},
	{regexp.MustCompile(`(?i)connection reset|\bEOF\b|broken pipe`), "Connection dropped"},
	{regexp.MustCompile(`(?i)stopped after \d+ redirects`), "Too many redirects"},
}

// failureReason turns a technical error into the words that the panel uses.
func failureReason(lastError string, statusCode int) string {
	if problem, found := strings.CutPrefix(lastError, errSignalProblem); found {
		return problem // in the words of the program itself
	}
	if statusCode != 0 && lastError != errExpectedTextMissing && lastError != errRobotCheck {
		return fmt.Sprintf(reasonStatus+" %d", statusCode)
	}
	for _, reason := range failureReasons {
		if reason.pattern.MatchString(lastError) {
			return reason.text
		}
	}
	return reasonUnknown
}

// spokenDuration is for the program on the desktop, which speaks English.
func spokenDuration(span time.Duration) string { return clientLanguages[0].duration(span) }

func countOf(count int, unit string) string {
	if count == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", count, unit)
}
