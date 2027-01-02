package sitechecker

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	workFileName = "work.json"
	workFormat   = 1

	longestDone  = 2000
	longestNext  = 1000
	longestOffer = 600
	highestScore = 100
)

var (
	errWorkTooLong    = fmt.Errorf("done can have %d characters, next %d, and offer %d", longestDone, longestNext, longestOffer)
	errWorkScore      = fmt.Errorf("a score is a number from 0 to %d, and score_before needs score_after", highestScore)
	errWorkNotSaved   = errors.New("the text could not be saved")
	errWorkUnreadable = errors.New("the texts for the reports cannot be read, so nothing was changed")

	// People paste lists with marks of their own.
	listMark = regexp.MustCompile(`^(?:[-–—•*·▪✓✔]\s*|\d{1,2}[.)]\s+)`)
)

// WorkNote is what a person wrote for one report: the work of a month, or of the
// first days with a client. Each line is an item of a list.
type WorkNote struct {
	Done string `json:"done"`
	Next string `json:"next"`
	// The score of the site, 0 to 100. A report can have the second one alone.
	ScoreBefore *int `json:"score_before"`
	ScoreAfter  *int `json:"score_after"`
	// Offer says how the work could go on.
	Offer string `json:"offer"`
}

func (n WorkNote) empty() bool {
	return n.Done == "" && n.Next == "" && n.Offer == "" && n.ScoreAfter == nil
}

// storedWork belongs to a report: a month, or firstPeriod, and the ID of a
// client or a site.
type storedWork struct {
	Period string `json:"period"`
	ID     string `json:"id"`
	WorkNote
	ChangedAt time.Time `json:"changed_at"`
}

type workFile struct {
	Format int          `json:"format"`
	Notes  []storedWork `json:"notes"`
	// Reminded is the last month with a message about texts that are missing.
	Reminded string `json:"reminded,omitempty"`
}

// items are the lines without the marks that a person typed before them.
func items(text string) []string {
	lines := []string{}
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(listMark.ReplaceAllString(strings.TrimSpace(line), "")); line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// tidyText keeps the lines and drops what a page cannot have.
func tidyText(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for index, line := range lines {
		line = strings.Map(func(letter rune) rune {
			switch {
			case unicode.IsSpace(letter):
				return ' '
			case unicode.IsControl(letter), letter == '\ufeff', letter == '\u200b', letter == '\u2060':
				return -1
			}
			return letter
		}, line)
		lines[index] = strings.TrimSpace(line)
	}
	return strings.TrimSpace(strings.Join(lines, "\n"))
}

func (n WorkNote) checked() (WorkNote, error) {
	n.Done, n.Next, n.Offer = tidyText(n.Done), tidyText(n.Next), tidyText(n.Offer)
	for text, longest := range map[string]int{n.Done: longestDone, n.Next: longestNext, n.Offer: longestOffer} {
		if text != "" && utf8.RuneCountInString(text) > longest {
			return n, errWorkTooLong
		}
	}
	for _, score := range []*int{n.ScoreBefore, n.ScoreAfter} {
		if score != nil && (*score < 0 || *score > highestScore) {
			return n, errWorkScore
		}
	}
	if n.ScoreBefore != nil && n.ScoreAfter == nil {
		return n, errWorkScore
	}
	all := strings.ReplaceAll(strings.Join([]string{n.Done, n.Next, n.Offer}, "\n"), "\n", " ")
	if missing := reportFonts().text.missing(all); missing != "" {
		return n, &errUndrawable{missing}
	}
	return n, nil
}

func (r *Reports) readWork() {
	r.work, r.workDamaged = workFile{Format: workFormat}, false
	content, err := os.ReadFile(r.workPath)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	stored := workFile{}
	if err == nil {
		err = json.Unmarshal(content, &stored)
	}
	if err == nil && stored.Format != workFormat {
		err = fmt.Errorf("format %d is unknown", stored.Format)
	}
	if err != nil {
		r.workDamaged = true
		r.logger.Error("The texts for the reports cannot be read", "file", r.workPath, "error", err)
		return
	}
	r.work = stored
}

// changeWorkLocked writes the new texts before they count.
func (r *Reports) changeWorkLocked(change func(work *workFile)) error {
	if r.workDamaged {
		return errWorkUnreadable
	}
	work := r.work
	work.Notes = slices.Clone(work.Notes)
	change(&work)
	content, err := json.MarshalIndent(work, "", "  ")
	if err == nil {
		err = os.MkdirAll(filepath.Dir(r.workPath), 0o700)
	}
	if err == nil {
		err = replaceFile(r.workPath, content)
	}
	if err != nil {
		return fmt.Errorf("%w: %w", errWorkNotSaved, err)
	}
	r.work = work
	return nil
}

func (r *Reports) workLocked(period, id string) WorkNote {
	for _, note := range r.work.Notes {
		if note.Period == period && note.ID == id {
			return note.WorkNote
		}
	}
	return WorkNote{}
}

// WorkStatus is a text with what was written before it, so that a person does
// not begin with an empty page.
type WorkStatus struct {
	WorkNote
	// Before is the last text about the same client or site.
	Before WorkNote `json:"before"`
	// UsualOffer is the offer that any client got last.
	UsualOffer string `json:"usual_offer"`
}

func (r *Reports) Work(month, id string, now time.Time) (WorkStatus, error) {
	period, err := r.workPeriod(month, id, now)
	if err != nil {
		return WorkStatus{}, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	status := WorkStatus{WorkNote: r.workLocked(period, id)}
	var before, offer storedWork
	for _, note := range r.work.Notes {
		// The first report comes before every month.
		earlier := period != firstPeriod && note.Period != period && (note.Period == firstPeriod || note.Period < period)
		if note.ID == id && earlier && (before.Period == "" || before.Period == firstPeriod || note.Period != firstPeriod && note.Period > before.Period) {
			before = note
		}
		if note.Offer != "" && note.ChangedAt.After(offer.ChangedAt) {
			offer = note
		}
	}
	status.Before, status.UsualOffer = before.WorkNote, offer.Offer
	return status, nil
}

// SetWork keeps a text, or forgets it if it is empty.
func (r *Reports) SetWork(month, id string, note WorkNote, now time.Time) error {
	period, err := r.workPeriod(month, id, now)
	if err != nil {
		return err
	}
	if note, err = note.checked(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.changeWorkLocked(func(work *workFile) {
		work.Notes = slices.DeleteFunc(work.Notes, func(other storedWork) bool { return other.Period == period && other.ID == id })
		if !note.empty() {
			work.Notes = append(work.Notes, storedWork{Period: period, ID: id, WorkNote: note, ChangedAt: now.UTC()})
		}
	})
}

// workPeriod names the report that a text belongs to, if there can be one.
func (r *Reports) workPeriod(month, id string, now time.Time) (string, error) {
	period := r.periodOf(month, now)
	if period != firstPeriod {
		if _, _, err := monthBounds(period, r.zone); err != nil {
			return "", errNoReport
		}
	}
	if _, found := r.clients.Get(id); found {
		return period, nil
	}
	if monitor, err := r.repo.store.Get(id); err == nil && monitor.Signal == nil {
		return period, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if stored := r.months[period]; stored != nil && slices.ContainsFunc(stored.Sites, func(site SiteMonth) bool { return site.ID == id }) {
		return period, nil
	}
	return "", errNoReport
}

// workCard reminds of the texts that are missing a day before the reports go.
func (w telegramWriter) workCard(month time.Time, clients []string) telegramCard {
	names := make([]string, len(clients))
	for index, name := range clients {
		names[index] = html.EscapeString(name)
	}
	card := telegramCard{text: fmt.Sprintf(w.workTomorrow, w.monthName(month)) + "\n" + fmt.Sprintf(w.workMissing, strings.Join(names, ", "))}
	if w.panelURL != "" {
		card.addLink(w.writeWork, w.panelURL+"/reports")
	}
	return card
}

// forgetWorkLocked drops the texts of the months that nobody can open any more.
func (r *Reports) forgetWorkLocked(oldest string, now time.Time) {
	old := func(note storedWork) bool {
		if note.Period == firstPeriod {
			return now.Sub(note.ChangedAt) > keptReports*31*24*time.Hour
		}
		return note.Period < oldest
	}
	if !slices.ContainsFunc(r.work.Notes, old) {
		return
	}
	if err := r.changeWorkLocked(func(work *workFile) { work.Notes = slices.DeleteFunc(work.Notes, old) }); err != nil {
		r.logger.Warn("The old texts for the reports stay", "error", err)
	}
}
