package sitechecker

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	_ "image/jpeg" // people have their logos in this format too
	"image/png"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	reportsFolder = "reports"
	// presentMonth names the month that is not over yet in an address.
	presentMonth  = "current"
	reportsFormat = 1
	keptReports   = 12 // months

	reportsLook      = time.Minute
	reportsFirstLook = 20 * time.Second
	// The last checks of the month get a little time to come in.
	monthSettles = 5 * time.Minute
	// Reports go out in the morning, not at midnight.
	reportsHour = 9
	// Nobody waits for the reports of the last month in the middle of the next.
	reportsLastDay = 10
	reportsRetry   = 15 * time.Minute
	// Telegram takes 20 messages a minute in a group.
	reportsPause = 3100 * time.Millisecond

	largestLogoFile   = 5 << 20
	largestLogoPixels = 16_000_000
	keptLogoWidth     = 680
	keptLogoHeight    = 160
	longestReportName = 60
)

var (
	errNoReport         = errors.New("there is no report about this site for this month")
	errNoTelegram       = errors.New("no Telegram chat is connected")
	errNotALogo         = errors.New("the logo must be a PNG or JPEG picture")
	errInvisibleLogo    = errors.New("the logo is white, so nobody would see it on the white page")
	errLogoTooLarge     = errors.New("the logo must have at most 5 MB and 16 megapixels")
	errInvalidLanguage  = errors.New("language must be one of en, uk, ru, de")
	errReportNameLength = fmt.Errorf("the name must have at most %d characters", longestReportName)

	reportFileName = regexp.MustCompile(`^\d{4}-\d{2}\.json$`)
)

// storedReports are the settings of the monthly reports.
type storedReports struct {
	// Send means that the reports go to Telegram on the first of each month.
	Send bool `json:"send,omitempty"`
	// Language is for the sites that have none of their own.
	Language string `json:"language,omitempty"`
	Name     string `json:"name,omitempty"`
	// Unsigned reports do not mention Site Checker.
	Unsigned bool `json:"unsigned,omitempty"`
	// Logo is a small PNG.
	Logo []byte `json:"logo,omitempty"`
}

// reportedMonth is a file in the archive. It holds the numbers, and the PDF is
// drawn when somebody wants it. A new logo or language works for old months.
type reportedMonth struct {
	Format int       `json:"format"`
	Month  string    `json:"month"`
	MadeAt time.Time `json:"made_at"`
	// ToldAt is when Telegram got the message before the files.
	ToldAt time.Time   `json:"told_at,omitzero"`
	Sites  []SiteMonth `json:"sites"`
}

// Reports keeps a report about every site for each month of the last year and
// sends them on the first of the month.
type Reports struct {
	dir          string
	settingsPath string
	repo         *FileMonitorRepository
	clients      *Clients
	policy       func() AlertPolicy
	telegram     func() *TelegramSender
	zone         *time.Location
	pause        time.Duration
	logger       *slog.Logger
	changed      chan struct{}

	saving   sync.Mutex
	mu       sync.Mutex
	settings storedReports
	logo     image.Image
	months   map[string]*reportedMonth
	trouble  string
	retryAt  time.Time
}

func NewReports(dataDir string, repo *FileMonitorRepository, clients *Clients, policy func() AlertPolicy, telegram func() *TelegramSender, logger *slog.Logger) *Reports {
	reports := &Reports{
		dir: filepath.Join(dataDir, reportsFolder), settingsPath: filepath.Join(dataDir, settingsFileName),
		repo: repo, clients: clients, policy: policy, telegram: telegram, zone: time.Local, pause: reportsPause, logger: logger, changed: make(chan struct{}, 1),
	}
	reports.reload()
	return reports
}

// reload reads the archive and the settings again after something else changed
// the files.
func (r *Reports) reload() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.months, r.trouble, r.retryAt = r.readMonths(), "", time.Time{}
	settings, err := readSettings(r.settingsPath)
	if err != nil {
		r.logger.Error("The settings of the reports cannot be read", "error", err)
		return
	}
	if settings.Reports == nil {
		settings.Reports = &storedReports{}
	}
	r.useLocked(*settings.Reports)
}

func (r *Reports) useLocked(settings storedReports) {
	r.settings, r.logo = settings, nil
	if len(settings.Logo) == 0 {
		return
	}
	logo, err := png.Decode(bytes.NewReader(settings.Logo))
	if err != nil {
		r.logger.Warn("The logo for the reports cannot be read", "error", err)
		return
	}
	r.logo = logo
}

func (r *Reports) readMonths() map[string]*reportedMonth {
	months := make(map[string]*reportedMonth)
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return months
	}
	for _, entry := range entries {
		if !reportFileName.MatchString(entry.Name()) {
			continue
		}
		var month reportedMonth
		content, err := os.ReadFile(filepath.Join(r.dir, entry.Name()))
		if err == nil {
			err = json.Unmarshal(content, &month)
		}
		if err != nil || month.Format != reportsFormat || month.Month+".json" != entry.Name() {
			r.logger.Warn("The reports of a month cannot be read", "file", entry.Name(), "error", err)
			continue
		}
		months[month.Month] = &month
	}
	return months
}

func (r *Reports) saveLocked(month *reportedMonth) error {
	content, err := json.Marshal(month)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(r.dir, 0o700); err != nil {
		return err
	}
	return replaceFile(filepath.Join(r.dir, month.Month+".json"), content)
}

// Run makes the reports soon after midnight on the first and sends them in the
// morning. After a pause it does what it missed.
func (r *Reports) Run(ctx context.Context) {
	timer := time.NewTimer(reportsFirstLook)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.changed:
		case <-timer.C:
		}
		r.look(ctx, time.Now())
		timer.Reset(reportsLook)
	}
}

func (r *Reports) look(ctx context.Context, now time.Time) {
	now = now.In(r.zone)
	first := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, r.zone)
	month := first.AddDate(0, -1, 0).Format(monthLayout)
	if now.Sub(first) < monthSettles || !r.keep(month, first, now) {
		return
	}
	r.mu.Lock()
	due := r.settings.Send && now.Hour() >= reportsHour && now.Day() <= reportsLastDay && !now.Before(r.retryAt)
	r.mu.Unlock()
	if !due {
		return
	}
	err := r.sendMonth(ctx, month)
	if ctx.Err() != nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case err != nil:
		if r.trouble == "" {
			r.logger.Error("The reports of the month did not arrive in Telegram, trying again soon", "error", err)
		}
		r.trouble, r.retryAt = err.Error(), now.Add(max(reportsRetry, retryAfter(err)))
	case r.trouble != "":
		r.trouble = ""
	}
}

func retryAfter(err error) time.Duration {
	var refused *AlertDeliveryError
	if errors.As(err, &refused) {
		return refused.RetryAfter
	}
	return 0
}

// keep makes the reports of a finished month once and forgets those that are
// older than a year.
func (r *Reports) keep(month string, first, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.months[month] != nil {
		return true
	}
	sites, err := r.repo.store.Month(month, r.zone, r.threshold(), now)
	for index := range sites {
		if client, found := r.clients.Of(sites[index].ID); found {
			sites[index].ClientID = client.ID
		}
	}
	made := &reportedMonth{Format: reportsFormat, Month: month, MadeAt: now.UTC(), Sites: sites}
	if err == nil {
		err = r.saveLocked(made)
	}
	if err != nil {
		if r.trouble == "" {
			r.logger.Error("The reports of the month are not saved, trying again soon", "error", err)
		}
		r.trouble = err.Error()
		return false
	}
	r.trouble = ""
	r.months[month] = made
	if len(sites) > 0 {
		r.logger.Info("The reports of the month are ready", "month", month, "sites", len(sites))
	}
	oldest := first.AddDate(0, -keptReports, 0).Format(monthLayout)
	for name := range r.months {
		if name >= oldest {
			continue
		}
		if err := os.Remove(filepath.Join(r.dir, name+".json")); err != nil {
			r.logger.Warn("The old reports stay", "month", name, "error", err)
			continue
		}
		delete(r.months, name)
	}
	return true
}

func (r *Reports) threshold() int { return max(1, r.policy().FailureThreshold) }

// reportGroup is what goes into one file.
type reportGroup struct {
	id     string // of the client, or of a site that belongs to nobody
	client Client
	sites  []SiteMonth
}

func (g reportGroup) report() clientReport {
	return clientReport{Client: g.client.Name, Without: g.client.Without, Sites: g.sites}
}

func (g reportGroup) sent() bool {
	return !slices.ContainsFunc(g.sites, func(site SiteMonth) bool { return site.SentAt.IsZero() })
}

// groups puts the sites of a client together, the way they belong today.
func (r *Reports) groups(sites []SiteMonth) []reportGroup {
	groups := []reportGroup{}
	for _, site := range sites {
		client, found := r.clientOf(site)
		if !found {
			groups = append(groups, reportGroup{id: site.ID, sites: []SiteMonth{site}})
			continue
		}
		index := slices.IndexFunc(groups, func(group reportGroup) bool { return group.id == client.ID })
		if index < 0 {
			index = len(groups)
			groups = append(groups, reportGroup{id: client.ID, client: client})
		}
		groups[index].sites = append(groups[index].sites, site)
	}
	return groups
}

func (r *Reports) clientOf(site SiteMonth) (Client, bool) {
	if _, err := r.repo.store.Get(site.ID); err != nil {
		return r.clients.Get(site.ClientID)
	}
	return r.clients.Of(site.ID)
}

// waiting lists the reports of a month that should be in Telegram but are not.
func (r *Reports) waiting(month string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := []string{}
	if !r.settings.Send || r.months[month] == nil {
		return ids
	}
	for _, group := range r.groups(r.months[month].Sites) {
		if !group.sent() && (group.client.ID == "" || group.client.Send) {
			ids = append(ids, group.id)
		}
	}
	return ids
}

// sendMonth sends what is not in Telegram yet. The first message makes a sound,
// and the files after it do not.
func (r *Reports) sendMonth(ctx context.Context, month string) error {
	r.mu.Lock()
	told := !r.months[month].ToldAt.IsZero()
	r.mu.Unlock()
	waiting := r.waiting(month)
	if len(waiting) == 0 {
		return nil
	}
	sender := r.telegram()
	if sender == nil {
		return errNoTelegram
	}
	if !told {
		if err := sender.sendWords(ctx, r.announcement(month, len(waiting), sender.writer())); err != nil {
			return err
		}
		r.remember(month, func(month *reportedMonth) { month.ToldAt = time.Now().UTC() })
	}
	var trouble error
	for _, id := range waiting {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.pause):
		}
		if !slices.Contains(r.waiting(month), id) {
			continue // somebody changed their mind
		}
		err := r.Send(ctx, month, id)
		if err == nil || errors.Is(err, errNoReport) {
			continue
		}
		// One file that Telegram does not take must not hold back the others. Two
		// of them mean that something else is wrong.
		if trouble != nil || retryAfter(err) > 0 {
			return err
		}
		trouble = err
	}
	if trouble != nil {
		return trouble
	}
	r.logger.Info("The reports of the month are in Telegram", "month", month, "reports", len(waiting))
	return nil
}

func (r *Reports) announcement(month string, count int, w telegramWriter) telegramCard {
	from, _, _ := monthBounds(month, r.zone)
	what := w.oneReport
	if count > 1 {
		what = w.manyReports(count)
	}
	card := telegramCard{text: fmt.Sprintf(w.reportsOf, w.monthName(from)) + "\n" + what}
	if w.panelURL != "" {
		card.addLink(w.reports, w.panelURL+"/reports")
	}
	return card
}

// reportFile is one file that a person can ask for.
type reportFile struct {
	id, name string
	months   []string // the newest first
}

// files lists the reports by name: of the clients, and of the sites on their
// own.
func (r *Reports) files(now time.Time) ([]reportFile, error) {
	present := now.In(r.zone).Format(monthLayout)
	sites, err := r.repo.store.Month(present, r.zone, r.threshold(), now)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var files []reportFile
	add := func(month string, sites []SiteMonth) {
		for _, group := range r.groups(sites) {
			index := slices.IndexFunc(files, func(file reportFile) bool { return file.id == group.id })
			if index < 0 {
				index = len(files)
				files = append(files, reportFile{id: group.id, name: cmp.Or(group.client.Name, shortSiteName(group.sites[0].URL))})
			}
			files[index].months = append(files[index].months, month)
		}
	}
	add(present, sites)
	for _, month := range slices.Backward(slices.Sorted(maps.Keys(r.months))) {
		if month != present {
			add(month, r.months[month].Sites)
		}
	}
	slices.SortStableFunc(files, func(a, b reportFile) int {
		return cmp.Compare(strings.ToLower(a.name), strings.ToLower(b.name))
	})
	return files, nil
}

// idOf names the report that a site is in.
func (r *Reports) idOf(siteID string) string {
	if client, found := r.clients.Of(siteID); found {
		return client.ID
	}
	return siteID
}

// remember changes a month in memory and on the disk. The sending goes on
// without the disk: a message that was sent does not come back.
func (r *Reports) remember(month string, change func(month *reportedMonth)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	stored := r.months[month]
	if stored == nil {
		return
	}
	change(stored)
	if err := r.saveLocked(stored); err != nil {
		r.logger.Error("The archive of the reports is not saved", "error", err)
	}
}

// Send sends the report of a client, or of one site, to Telegram.
func (r *Reports) Send(ctx context.Context, month, id string) error {
	report, err := r.Report(month, id, "", time.Now())
	if err != nil {
		return err
	}
	sender := r.telegram()
	if sender == nil {
		return errNoTelegram
	}
	fields := map[string]string{"chat_id": sender.chatID, "caption": report.Caption, "disable_notification": "true"}
	if err := sender.upload(ctx, sender.token, "sendDocument", fields, telegramFile{field: "document", name: report.Name, content: report.Content}); err != nil {
		return err
	}
	r.remember(month, func(stored *reportedMonth) {
		for index := range stored.Sites {
			if slices.Contains(report.Sites, stored.Sites[index].ID) {
				stored.Sites[index].SentAt = time.Now().UTC()
			}
		}
	})
	return nil
}

// ReadyReport is a PDF with the words that go along.
type ReadyReport struct {
	Name    string
	Caption string
	Content []byte
	// Sites are the IDs of the sites inside.
	Sites []string
}

// Report draws the report of a client, or of one site. The present month is
// possible as well.
func (r *Reports) Report(month, id, language string, now time.Time) (ReadyReport, error) {
	if month == presentMonth {
		month = now.In(r.zone).Format(monthLayout)
	}
	from, _, err := monthBounds(month, r.zone)
	if err != nil {
		return ReadyReport{}, errNoReport
	}
	sites, err := r.sitesOf(month, now)
	if err != nil {
		return ReadyReport{}, err
	}
	group, found := r.group(sites, id)
	if !found {
		return ReadyReport{}, errNoReport
	}
	r.mu.Lock()
	look := ReportLook{Logo: r.logo, Name: r.settings.Name, Signed: !r.settings.Unsigned}
	usual := r.settings.Language
	r.mu.Unlock()
	report := group.report()
	ready := ReadyReport{Name: reportName(group.name(), month)}
	for _, site := range group.sites {
		ready.Sites = append(ready.Sites, site.ID)
	}
	words := languageFor(language, r.languageOf(group.sites[0]), usual)
	ready.Caption, ready.Content = words.caption(report, from), monthlyReport(report, words, look, r.zone)
	return ready, nil
}

// group finds what belongs into the file of a client or of a single site.
func (r *Reports) group(sites []SiteMonth, id string) (reportGroup, bool) {
	groups := r.groups(sites)
	if index := slices.IndexFunc(groups, func(group reportGroup) bool { return group.id == id }); index >= 0 {
		return groups[index], true
	}
	for _, group := range groups {
		if index := slices.IndexFunc(group.sites, func(site SiteMonth) bool { return site.ID == id }); index >= 0 {
			group.id, group.sites = id, group.sites[index:index+1]
			return group, true
		}
	}
	return reportGroup{}, false
}

// name is for the file: the client if there is more than one site inside.
func (g reportGroup) name() string {
	if len(g.sites) > 1 {
		return g.client.Name
	}
	return siteName(g.sites[0].URL)
}

// languageOf is the language of the client or the site today, even in an old
// report.
func (r *Reports) languageOf(site SiteMonth) string {
	if client, found := r.clientOf(site); found {
		return client.Language
	}
	if monitor, err := r.repo.store.Get(site.ID); err == nil {
		return monitor.ClientLanguage
	}
	return site.Language
}

func (r *Reports) sitesOf(month string, now time.Time) ([]SiteMonth, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if stored := r.months[month]; stored != nil {
		return slices.Clone(stored.Sites), nil
	}
	if month != now.In(r.zone).Format(monthLayout) {
		return nil, errNoReport
	}
	return r.repo.store.Month(month, r.zone, r.threshold(), now)
}

// reportName keeps the letters of every language and drops what a file name
// cannot have.
func reportName(name, month string) string {
	name = strings.Map(func(letter rune) rune {
		if unicode.IsLetter(letter) || unicode.IsDigit(letter) || letter == '.' || letter == '-' {
			return letter
		}
		return '-'
	}, name)
	if letters := []rune(name); len(letters) > longestReportName {
		name = string(letters[:longestReportName])
	}
	return strings.Trim(name, "-.") + "-" + month + ".pdf"
}

// ReportsStatus is what the panel shows.
type ReportsStatus struct {
	Send     bool   `json:"send"`
	Language string `json:"language"`
	Name     string `json:"name"`
	Signed   bool   `json:"signed"`
	// Logo is the address of the logo, if there is one.
	Logo     string `json:"logo,omitempty"`
	Telegram bool   `json:"telegram"`
	// NextAt is when the next reports go to Telegram.
	NextAt time.Time           `json:"next_at"`
	Error  string              `json:"error,omitempty"`
	Months []ReportMonthStatus `json:"months"`
}

type ReportMonthStatus struct {
	Month string `json:"month"`
	// Current means that the month is not over yet.
	Current bool               `json:"current,omitempty"`
	Sites   []ReportSiteStatus `json:"sites"`
}

type ReportSiteStatus struct {
	ID       string `json:"id"`
	URL      string `json:"url"`
	Language string `json:"language"`
	// ClientID is empty for a site that belongs to nobody.
	ClientID string `json:"client_id,omitempty"`
	// Known means that the site is still on the list.
	Known         bool      `json:"known"`
	Checks        int       `json:"checks"`
	Failed        int       `json:"failed"`
	UptimePercent float64   `json:"uptime_percent"`
	Outages       int       `json:"outages"`
	SentAt        time.Time `json:"sent_at,omitzero"`
}

// Panel is a part of the settings that every page of the panel knows.
func (r *Reports) Panel() PanelReports {
	r.mu.Lock()
	defer r.mu.Unlock()
	settings := PanelReports{Send: r.settings.Send, Name: r.settings.Name}
	if r.logo != nil {
		settings.Logo = fmt.Sprintf("/api/v1/reports/logo?%08x", crc32.ChecksumIEEE(r.settings.Logo))
	}
	return settings
}

// Status lists the reports, the newest first.
func (r *Reports) Status(now time.Time) (ReportsStatus, error) {
	now = now.In(r.zone)
	present := now.Format(monthLayout)
	sites, err := r.repo.store.Month(present, r.zone, r.threshold(), now)
	if err != nil {
		return ReportsStatus{}, err
	}
	next := time.Date(now.Year(), now.Month(), 1, reportsHour, 0, 0, 0, r.zone)
	if !now.Before(next) {
		next = time.Date(now.Year(), now.Month()+1, 1, reportsHour, 0, 0, 0, r.zone)
	}
	telegram := r.telegram() != nil

	panel := r.Panel()

	r.mu.Lock()
	defer r.mu.Unlock()
	status := ReportsStatus{
		Send: r.settings.Send, Language: languageFor(r.settings.Language).Code, Name: r.settings.Name, Signed: !r.settings.Unsigned,
		Logo: panel.Logo, Telegram: telegram, NextAt: next, Error: r.trouble, Months: []ReportMonthStatus{},
	}
	if len(sites) > 0 {
		status.Months = append(status.Months, ReportMonthStatus{Month: present, Current: true, Sites: r.siteStatusesLocked(sites)})
	}
	for _, month := range slices.Backward(slices.Sorted(maps.Keys(r.months))) {
		if stored := r.months[month]; month != present && len(stored.Sites) > 0 {
			status.Months = append(status.Months, ReportMonthStatus{Month: month, Sites: r.siteStatusesLocked(stored.Sites)})
		}
	}
	return status, nil
}

func (r *Reports) siteStatusesLocked(sites []SiteMonth) []ReportSiteStatus {
	statuses := make([]ReportSiteStatus, len(sites))
	for index, site := range sites {
		_, err := r.repo.store.Get(site.ID)
		client, _ := r.clientOf(site)
		statuses[index] = ReportSiteStatus{
			ID: site.ID, URL: site.URL, ClientID: client.ID, Known: err == nil, Language: languageFor(r.languageOf(site), r.settings.Language).Code,
			Checks: site.Checks, Failed: site.Failed, UptimePercent: site.stats().UptimePercent, Outages: len(site.Outages), SentAt: site.SentAt,
		}
	}
	return statuses
}

// ReportsChoice is what a person sets for all reports.
type ReportsChoice struct {
	Send     bool   `json:"send"`
	Language string `json:"language"`
	Name     string `json:"name"`
	Signed   bool   `json:"signed"`
}

func (r *Reports) Choose(choice ReportsChoice) error {
	choice.Name = strings.Join(strings.Fields(choice.Name), " ")
	if languageOf(choice.Language) == nil {
		return errInvalidLanguage
	}
	if utf8.RuneCountInString(choice.Name) > longestReportName {
		return errReportNameLength
	}
	if missing := reportFonts().title.missing(choice.Name); missing != "" {
		return &errUndrawable{missing}
	}
	return r.change(func(settings *storedReports) {
		settings.Send, settings.Language, settings.Name, settings.Unsigned = choice.Send, choice.Language, choice.Name, !choice.Signed
	})
}

// errUndrawable names the letters that would be empty boxes in the report.
type errUndrawable struct{ letters string }

func (e *errUndrawable) Error() string {
	return "a report cannot show these characters: " + e.letters
}

// change saves the settings, one change after another, and lets go of the lock
// for the time of the writing.
func (r *Reports) change(change func(settings *storedReports)) error {
	r.saving.Lock()
	defer r.saving.Unlock()
	r.mu.Lock()
	settings := r.settings
	r.mu.Unlock()
	change(&settings)
	if err := changeSettings(r.settingsPath, func(stored *storedSettings) { stored.Reports = &settings }); err != nil {
		return fmt.Errorf("%w: %w", errSettingsNotSaved, err)
	}
	r.mu.Lock()
	r.trouble, r.retryAt = "", time.Time{}
	r.useLocked(settings)
	r.mu.Unlock()
	nudge(r.changed)
	return nil
}

// SetLogo keeps a small copy of the picture, without what a camera or a program
// wrote into the file. No content removes the logo.
func (r *Reports) SetLogo(content []byte) error {
	var kept []byte
	if len(content) > 0 {
		if len(content) > largestLogoFile {
			return errLogoTooLarge
		}
		about, _, err := image.DecodeConfig(bytes.NewReader(content))
		if err != nil || about.Width < 1 || about.Height < 1 {
			return errNotALogo
		}
		if about.Width > largestLogoPixels/about.Height {
			return errLogoTooLarge
		}
		picture, _, err := image.Decode(bytes.NewReader(content))
		if err != nil {
			return errNotALogo
		}
		ink := inkBounds(picture)
		if ink.Empty() {
			return errInvisibleLogo
		}
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, shrunk(picture, ink, keptLogoWidth, keptLogoHeight)); err != nil {
			return errNotALogo
		}
		kept = encoded.Bytes()
	}
	return r.change(func(settings *storedReports) { settings.Logo = kept })
}

func (r *Reports) Logo() []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.settings.Logo
}
