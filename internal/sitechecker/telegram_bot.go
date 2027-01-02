package sitechecker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	telegramPollTime      = 50 * time.Second
	telegramPollMargin    = 15 * time.Second
	telegramFirstPause    = 5 * time.Second
	telegramLongestPause  = time.Minute
	telegramConflictPause = time.Minute
	telegramMaxConflicts  = 3

	telegramCommandStart   = "start"
	telegramCommandStatus  = "status"
	telegramCommandHelp    = "help"
	telegramCommandUnknown = "unknown"
	telegramCommandTake    = "take"
	telegramCommandNote    = "note"
)

type telegramCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

// menu lists the commands that work here, for the menu of the bot.
func (l *botLanguage) menu(reports bool) []telegramCommand {
	var commands []telegramCommand
	for index, name := range []string{telegramCommandStatus, telegramCommandSites, telegramCommandReport, telegramCommandSettings, telegramCommandHelp} {
		if name != telegramCommandReport || reports {
			commands = append(commands, telegramCommand{Command: name, Description: l.commands[index]})
		}
	}
	return commands
}

// oldTelegramCommands are the menu of the bot before version 0.10.
var oldTelegramCommands = []telegramCommand{
	{Command: telegramCommandStatus, Description: "How your sites are doing now"},
	{Command: telegramCommandHelp, Description: "What this bot does"},
}

func (w telegramWriter) welcomeCard() telegramCard {
	return telegramCard{
		banner:   telegramBannerConnected,
		language: w.Code,
		text:     w.welcome,
		buttons:  []telegramButton{{Text: w.sites, CallbackData: telegramCommandStatus, Style: telegramStyleMain}},
	}
}

// helpCard has no picture: a big "Connected" says nothing to a person who asked
// for something else. Known is false after a command that does not exist.
func (w telegramWriter) helpCard(known, reports bool) telegramCard {
	var lines []string
	for _, command := range w.menu(reports) {
		lines = append(lines, "/"+command.Command+" – "+lowerFirst(command.Description))
	}
	text := w.help
	if !known {
		text = w.unknown
	}
	return telegramCard{
		text:    fmt.Sprintf(text, strings.Join(lines, "\n")),
		buttons: []telegramButton{{Text: w.sites, CallbackData: telegramCommandStatus, Style: telegramStyleMain}},
	}
}

// TelegramBot gives the bot the look of Site Checker and answers the chat
// that receives the alerts. Alerts do not depend on it.
type TelegramBot struct {
	senders       chan *TelegramSender
	logger        *slog.Logger
	firstPause    time.Duration
	conflictPause time.Duration
}

func NewTelegramBot(logger *slog.Logger) *TelegramBot {
	return &TelegramBot{
		senders:       make(chan *TelegramSender, 1),
		logger:        logger,
		firstPause:    telegramFirstPause,
		conflictPause: telegramConflictPause,
	}
}

// Use switches to the Telegram settings of these channels. Calls must not
// overlap. Only the newest settings matter, so it never waits for Run.
func (b *TelegramBot) Use(channels AlertChannels) {
	sender, _ := channels[alertChannelTelegram].(*TelegramSender)
	select {
	case <-b.senders:
	default:
	}
	b.senders <- sender
}

func (b *TelegramBot) Run(ctx context.Context) {
	var current sync.WaitGroup
	stop := func() {}
	for {
		select {
		case <-ctx.Done():
			stop()
			current.Wait()
			return
		case sender := <-b.senders:
			stop()
			current.Wait()
			if sender == nil || sender.monitors == nil {
				continue
			}
			senderCtx, cancel := context.WithCancel(ctx)
			stop = cancel
			current.Go(func() { b.serve(senderCtx, sender) })
		}
	}
}

func (b *TelegramBot) serve(ctx context.Context, sender *TelegramSender) {
	defer sender.listens.Store(false)
	chat := telegramConversation{sender: sender, logger: b.logger}
	defer chat.work.Wait()
	pause, conflicts, reachable := b.firstPause, 0, true
	for ctx.Err() == nil {
		err := chat.next(ctx)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			if !reachable {
				b.logger.Info("Telegram bot answers again")
			}
			pause, conflicts, reachable = b.firstPause, 0, true
			sender.listens.Store(true)
			continue
		}
		var refused *AlertDeliveryError
		wait := pause
		switch {
		case errors.As(err, &refused) && refused.StatusCode == http.StatusConflict:
			// Finding a chat in the panel interrupts a poll once. If it goes on,
			// the bot belongs to another program too, and that program wins.
			if conflicts++; conflicts == telegramMaxConflicts {
				b.logger.Warn("Another program reads the messages of this Telegram bot, so it does not answer commands here. Alerts still arrive.")
				return
			}
			wait = b.conflictPause
		case errors.As(err, &refused) && refused.Permanent:
			b.logger.Warn("Telegram bot does not answer commands", "error", err)
			return
		default:
			if reachable {
				b.logger.Warn("Telegram bot does not answer for now", "error", err)
			}
			reachable = false
			if refused != nil {
				wait = max(wait, refused.RetryAfter)
			}
			pause = min(pause*2, telegramLongestPause)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

type telegramUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
}

type telegramIncoming struct {
	ID   int64  `json:"message_id"`
	Date int64  `json:"date"`
	Text string `json:"text"`
	Chat struct {
		ID       int64  `json:"id"`
		Type     string `json:"type"`
		Username string `json:"username"`
	} `json:"chat"`
	Keyboard *telegramKeyboard `json:"reply_markup"`
}

// telegramTap is a press of a button under a message of the bot.
type telegramTap struct {
	ID   string `json:"id"`
	Data string `json:"data"`
	From struct {
		FirstName string `json:"first_name"`
		Language  string `json:"language_code"`
	} `json:"from"`
	Message *telegramIncoming `json:"message"`
}

type telegramUpdate struct {
	ID          int64             `json:"update_id"`
	Message     *telegramIncoming `json:"message"`
	ChannelPost *telegramIncoming `json:"channel_post"`
	Callback    *telegramTap      `json:"callback_query"`
}

type telegramConversation struct {
	sender *TelegramSender
	logger *slog.Logger
	bot    telegramUser
	offset int64
	caught bool
	// Dressed is the language that the bot shows itself in.
	dressed string
	// Work goes on while the bot listens, such as a check of a site.
	work sync.WaitGroup
}

// next introduces the bot or waits for the next messages and answers them.
func (c *telegramConversation) next(ctx context.Context) error {
	s := c.sender
	if c.bot.ID == 0 {
		if err := s.call(ctx, s.token, "getMe", struct{}{}, &c.bot); err != nil {
			return err
		}
	}
	if language := s.settings.language(); c.dressed != language.Code {
		c.dressed = language.Code
		if err := s.dressUp(ctx, c.bot, language); err != nil && ctx.Err() == nil {
			c.logger.Warn("Telegram bot did not get the whole look of Site Checker", "error", err)
		}
	}

	wait := telegramPollTime
	if !c.caught {
		wait = 0
	}
	var updates []telegramUpdate
	// Telegram remembers "allowed_updates" for the next program that asks, so
	// this one leaves it out: finding a chat needs the other kinds.
	if err := s.patient(wait).call(ctx, s.token, "getUpdates", map[string]int64{"offset": c.offset, "timeout": int64(wait / time.Second)}, &updates); err != nil {
		return err
	}
	command := ""
	for _, update := range updates {
		c.offset = max(c.offset, update.ID+1)
		// Three taps on Start need one answer, and the sites matter most.
		if asked := c.commandIn(ctx, update); command != telegramCommandStatus {
			command = cmp.Or(asked, command)
		}
	}
	// A Start from before the connection has had its answer: the first message
	// of Site Checker. Other old words are not worth one, except a question
	// about the sites.
	if command != telegramCommandStatus && !c.caught {
		command = ""
	}
	c.caught = true
	if err := c.answer(ctx, command); err != nil && ctx.Err() == nil {
		c.logger.Warn("Telegram bot did not answer", "command", command, "error", err)
	}
	return nil
}

func (c *telegramConversation) commandIn(ctx context.Context, update telegramUpdate) string {
	if callback := update.Callback; callback != nil {
		if callback.Message == nil || !c.isOurs(callback.Message) {
			return ""
		}
		if callback.Data == telegramCommandTake {
			c.take(ctx, callback)
			return ""
		}
		if command, details, _ := strings.Cut(callback.Data, ":"); command == telegramCommandNote {
			c.note(ctx, callback, details)
			return ""
		}
		if c.menu(ctx, callback) {
			return ""
		}
		c.answerTap(ctx, callback, "")
		if callback.Data == telegramCommandStatus {
			return telegramCommandStatus
		}
		return ""
	}
	message := cmp.Or(update.Message, update.ChannelPost)
	if message == nil || !c.isOurs(message) {
		return ""
	}
	return telegramCommandOf(message.Text, c.bot.Username, message.Chat.Type == "private")
}

// answerTap stops the loading mark on the button and can show a short text
// over the chat. Telegram refuses a late answer, which changes nothing.
func (c *telegramConversation) answerTap(ctx context.Context, tap *telegramTap, text string) {
	_ = c.sender.call(ctx, c.sender.token, "answerCallbackQuery", map[string]any{"callback_query_id": tap.ID, "text": text}, nil)
}

// take is the answer to "I am on it": no more reminders about the outages
// that the message told about.
func (c *telegramConversation) take(ctx context.Context, tap *telegramTap) {
	w := c.sender.writer()
	repo, err := c.sender.monitors.acknowledgements()
	var taken, earlier []Incident
	person := strings.TrimSpace(tap.From.FirstName)
	group := tap.Message.Chat.Type != "private" // a group wants to know who
	sent := time.Unix(tap.Message.Date, 0)
	if tap.Message.Date == 0 { // Telegram has no date for a very old message
		sent = time.Now()
	}
	if err == nil {
		taken, earlier, err = repo.AcknowledgeOutages(ctx, sent, person)
	}
	if err != nil {
		c.logger.Warn("An outage was not acknowledged", "error", err)
		c.answerTap(ctx, tap, w.notSaved)
		return
	}
	c.removeTakeButton(ctx, tap.Message)
	switch {
	case len(taken) > 0:
		c.answerTap(ctx, tap, "")
		if err := c.sender.show(ctx, w.takenCard(taken, c.sender.namesOf(ctx, taken), group)); err != nil && ctx.Err() == nil {
			c.logger.Warn("Telegram bot did not answer", "command", telegramCommandTake, "error", err)
		}
	case len(earlier) > 0 && !group && earlier[0].AcknowledgedBy == person:
		c.answerTap(ctx, tap, w.youTook)
	case len(earlier) > 0:
		c.answerTap(ctx, tap, fmt.Sprintf(w.taken, cmp.Or(earlier[0].AcknowledgedBy, w.somebody)))
	default:
		c.answerTap(ctx, tap, w.over)
	}
}

func (c *telegramConversation) removeTakeButton(ctx context.Context, message *telegramIncoming) {
	if message.Keyboard == nil {
		return
	}
	rows := [][]telegramButton{}
	for _, row := range message.Keyboard.Rows {
		row = slices.DeleteFunc(row, func(button telegramButton) bool { return button.CallbackData == telegramCommandTake })
		if len(row) > 0 {
			rows = append(rows, row)
		}
	}
	_ = c.sender.call(ctx, c.sender.token, "editMessageReplyMarkup", map[string]any{
		"chat_id": c.sender.chatID, "message_id": message.ID, "reply_markup": telegramKeyboard{Rows: rows},
	}, nil)
}

// takenCard stays in the chat: who takes care of which sites, since when, and
// what happens next.
func (w telegramWriter) takenCard(taken []Incident, names []string, group bool) telegramCard {
	who, what := w.youTook, w.untilOne
	if person := taken[0].AcknowledgedBy; group {
		who = fmt.Sprintf(w.personTook, html.EscapeString(cmp.Or(person, w.somebody)))
	}
	if len(taken) > 1 {
		who, what = who+": "+w.count(len(taken), w.siteForms), w.untilAll
	}
	card := telegramCard{silent: true, text: "👍 <b>" + who + "</b>\n" + fmt.Sprintf(w.takenAt, w.time(taken[0].AcknowledgedAt, taken[0].AcknowledgedAt)) + " " + what}
	if len(names) > 0 {
		card.text += "\n\n" + w.list(names, telegramAlertLength-telegramLength(card.text))
	}
	return card
}

// namesOf returns the names of the sites in the order of the alphabet. An
// answer without them is better than none.
func (s *TelegramSender) namesOf(ctx context.Context, incidents []Incident) []string {
	var names []string
	for _, incident := range incidents {
		if monitor, err := s.monitors.Get(ctx, incident.MonitorID); err == nil {
			names = append(names, html.EscapeString(shortSiteName(monitor.URL)))
		}
	}
	slices.Sort(names)
	return names
}

// isOurs keeps the sites private: anyone can find a bot by its name.
func (c *telegramConversation) isOurs(message *telegramIncoming) bool {
	if name, isName := strings.CutPrefix(c.sender.chatID, "@"); isName {
		return strings.EqualFold(name, message.Chat.Username)
	}
	return strconv.FormatInt(message.Chat.ID, 10) == c.sender.chatID
}

// telegramCommandOf reads "/status" and "/status@our_bot". Words without a
// command are for the bot in a private chat only.
func telegramCommandOf(text, username string, private bool) string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return ""
	}
	name, isCommand := strings.CutPrefix(words[0], "/")
	addressed := false
	if isCommand {
		var addressee string
		name, addressee, addressed = strings.Cut(name, "@")
		if addressed && !strings.EqualFold(addressee, username) {
			return ""
		}
	}
	if !isCommand && !private {
		return ""
	}
	switch name = strings.ToLower(name); name {
	case telegramCommandStart, telegramCommandStatus, telegramCommandHelp, telegramCommandSites, telegramCommandReport, telegramCommandSettings:
		return name
	}
	// In a group the command can belong to another bot.
	if private || addressed {
		return telegramCommandUnknown
	}
	return ""
}

func (c *telegramConversation) answer(ctx context.Context, command string) error {
	s := c.sender
	writer, reports := s.writer(), s.monitors.reports != nil
	var card telegramCard
	var err error
	switch command {
	case telegramCommandStatus:
		card, err = s.statusCard(ctx)
	case telegramCommandSites:
		card, err = s.sitesMenu(ctx, 0)
	case telegramCommandStart:
		card = writer.welcomeCard()
	case telegramCommandSettings:
		card = s.settingsMenu()
	case telegramCommandHelp:
		card = writer.helpCard(true, reports)
	case telegramCommandUnknown:
		card = writer.helpCard(false, reports)
	case telegramCommandReport:
		if card = writer.helpCard(false, false); reports {
			card, err = s.reportsMenu(0)
		}
	default:
		return nil
	}
	if err != nil {
		return errors.Join(err, s.show(ctx, telegramCard{text: writer.noData}))
	}
	return s.show(ctx, card)
}

// patient returns a client for a request that Telegram holds open.
func (c *TelegramClient) patient(wait time.Duration) *TelegramClient {
	httpClient := *c.client
	httpClient.Timeout = wait + telegramPollMargin
	return &TelegramClient{baseURL: c.baseURL, userAgent: c.userAgent, client: &httpClient}
}

// dressUp gives a new bot a picture, a description, and a menu. Whatever the
// owner has set in @BotFather stays, and only the words of Site Checker change
// with the language.
func (s *TelegramSender) dressUp(ctx context.Context, bot telegramUser, language *botLanguage) error {
	return errors.Join(s.setPhoto(ctx, bot), s.setTexts(ctx, language), s.setCommands(ctx, language))
}

func (s *TelegramSender) setPhoto(ctx context.Context, bot telegramUser) error {
	var photos struct {
		Count int `json:"total_count"`
	}
	if err := s.call(ctx, s.token, "getUserProfilePhotos", map[string]int64{"user_id": bot.ID, "limit": 1}, &photos); err != nil {
		return fmt.Errorf("read the picture of the bot: %w", err)
	}
	if photos.Count > 0 {
		return nil
	}
	content, err := telegramPictures.ReadFile("telegram/avatar.jpg")
	if err != nil {
		return err
	}
	fields := map[string]string{"photo": `{"type":"static","photo":"attach://avatar"}`}
	if err := s.upload(ctx, s.token, "setMyProfilePhoto", fields, telegramFile{field: "avatar", name: "avatar.jpg", content: content}); err != nil {
		return fmt.Errorf("set the picture of the bot: %w", err)
	}
	return nil
}

func (s *TelegramSender) setTexts(ctx context.Context, language *botLanguage) error {
	var errs []error
	for _, text := range []struct {
		get, set, field string
		value           func(*botLanguage) string
	}{
		{"getMyDescription", "setMyDescription", "description", func(l *botLanguage) string { return l.about }},
		{"getMyShortDescription", "setMyShortDescription", "short_description", func(l *botLanguage) string { return l.aboutShort }},
	} {
		var current map[string]string
		if err := s.call(ctx, s.token, text.get, struct{}{}, &current); err != nil {
			errs = append(errs, fmt.Errorf("read the description of the bot: %w", err))
			continue
		}
		present, wanted := current[text.field], text.value(language)
		ours := present == "" || slices.ContainsFunc(botLanguages, func(l *botLanguage) bool { return text.value(l) == present })
		if !ours || present == wanted {
			continue
		}
		if err := s.call(ctx, s.token, text.set, map[string]string{text.field: wanted}, nil); err != nil {
			errs = append(errs, fmt.Errorf("set the description of the bot: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (s *TelegramSender) setCommands(ctx context.Context, language *botLanguage) error {
	var current []telegramCommand
	if err := s.call(ctx, s.token, "getMyCommands", struct{}{}, &current); err != nil {
		return fmt.Errorf("read the commands of the bot: %w", err)
	}
	wanted := language.menu(s.monitors.reports != nil)
	ours := len(current) == 0 || slices.Equal(current, oldTelegramCommands) || slices.ContainsFunc(botLanguages, func(l *botLanguage) bool {
		return slices.Equal(current, l.menu(true)) || slices.Equal(current, l.menu(false))
	})
	if !ours || slices.Equal(current, wanted) {
		return nil
	}
	if err := s.call(ctx, s.token, "setMyCommands", map[string]any{"commands": wanted}, nil); err != nil {
		return fmt.Errorf("set the commands of the bot: %w", err)
	}
	return nil
}
