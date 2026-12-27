package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	copiesFolder    = "backups"
	copyNamePrefix  = "site-checker-"
	copyLookEvery   = 10 * time.Minute
	copyFirstLook   = time.Minute
	keptDailyCopies = 14
	keptMonths      = 3
)

// DailyCopies makes a sealed copy of the data every day and forgets old ones.
// They lie next to the data, so another computer has to fetch them: a copy on
// the same disk does not help against a broken disk.
type DailyCopies struct {
	dir      string
	password string
	settings string // of the server
	keeper   *DataKeeper
	// tell writes to the person when there is no copy of the day.
	tell   func(ctx context.Context, text string) error
	logger *slog.Logger

	mu      sync.Mutex
	status  DailyCopiesStatus
	toldDay string
}

// DailyCopiesStatus is what the panel shows.
type DailyCopiesStatus struct {
	Count  int        `json:"count"`
	LastAt *time.Time `json:"last_at,omitempty"`
	Error  string     `json:"error,omitempty"`
}

func NewDailyCopies(dataDir, password, serverSettings string, keeper *DataKeeper, tell func(context.Context, string) error, logger *slog.Logger) *DailyCopies {
	copies := &DailyCopies{dir: filepath.Join(dataDir, copiesFolder), password: password, settings: serverSettings, keeper: keeper, tell: tell, logger: logger}
	copies.count()
	return copies
}

func (d *DailyCopies) Status() DailyCopiesStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.status
}

// Run makes the copy of the day soon after midnight, or soon after the start.
func (d *DailyCopies) Run(ctx context.Context) {
	timer := time.NewTimer(copyFirstLook)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		d.look(ctx, time.Now())
		timer.Reset(copyLookEvery)
	}
}

func (d *DailyCopies) look(ctx context.Context, now time.Time) {
	day := now.Format(time.DateOnly)
	path := filepath.Join(d.dir, copyNamePrefix+day+copyExtension)
	if _, err := os.Stat(path); err == nil {
		return
	}
	// Without sites there is nothing to lose, and an empty copy would push out
	// one that holds something.
	if d.keeper.repo.store.Count() == 0 {
		return
	}
	err := d.make(path, now)
	if errors.Is(err, errCopyBusy) {
		return
	}
	d.mu.Lock()
	d.status.Error = ""
	tell := err != nil && d.toldDay != day
	if err != nil {
		d.status.Error, d.toldDay = err.Error(), day
	}
	d.mu.Unlock()
	if err != nil {
		d.logger.Error("There is no copy of the data today, trying again soon", "error", err)
		if tell && d.tell != nil {
			if err := d.tell(ctx, "The checks go on, but today's copy of the data was not saved: "+err.Error()); err != nil {
				d.logger.Warn("The message about the missing copy did not arrive", "error", err)
			}
		}
		return
	}
	d.forget()
	d.count()
	d.logger.Info("The copy of the day is saved and opens", "file", filepath.Base(path))
}

// make writes the copy and then opens it, because only a copy that opens is one.
func (d *DailyCopies) make(path string, now time.Time) error {
	if !d.keeper.busy.TryLock() {
		return errCopyBusy
	}
	defer d.keeper.busy.Unlock()
	if err := os.MkdirAll(d.dir, 0o700); err != nil {
		return err
	}
	temporary := path + ".new"
	defer func() { _ = os.Remove(temporary) }()
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	err = d.keeper.Write(file, d.password, d.settings, now)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return fmt.Errorf("write the copy: %w", err)
	}
	if err := d.try(temporary); err != nil {
		return fmt.Errorf("open the copy again: %w", err)
	}
	return os.Rename(temporary, path)
}

func (d *DailyCopies) try(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	folder, err := os.MkdirTemp(d.dir, "opening-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(folder) }()
	_, err = unpackCopy(file, d.password, folder)
	return err
}

// days lists the days of the copies, the newest first.
func (d *DailyCopies) days() []string {
	entries, err := os.ReadDir(d.dir)
	if err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			d.logger.Warn("The folder with the copies cannot be read", "error", err)
		}
		return nil
	}
	var days []string
	for _, entry := range entries {
		day, ours := strings.CutPrefix(entry.Name(), copyNamePrefix)
		day, whole := strings.CutSuffix(day, copyExtension)
		if _, err := time.Parse(time.DateOnly, day); ours && whole && err == nil {
			days = append(days, day)
		}
	}
	slices.Sort(days)
	slices.Reverse(days)
	return days
}

func (d *DailyCopies) forget() {
	for _, day := range forgottenDays(d.days()) {
		if err := os.Remove(filepath.Join(d.dir, copyNamePrefix+day+copyExtension)); err != nil {
			d.logger.Warn("An old copy stays", "error", err)
		}
	}
}

// forgottenDays keeps the last days and the first copy of each of the last
// months. The days come with the newest first.
func forgottenDays(days []string) []string {
	kept := make(map[string]bool)
	for _, day := range days[:min(len(days), keptDailyCopies)] {
		kept[day] = true
	}
	firstOfMonth := make(map[string]string)
	var months []string
	for _, day := range days {
		month := day[:len("2006-01")]
		if firstOfMonth[month] == "" {
			months = append(months, month)
		}
		firstOfMonth[month] = day
	}
	for _, month := range months[:min(len(months), keptMonths)] {
		kept[firstOfMonth[month]] = true
	}
	return slices.DeleteFunc(slices.Clone(days), func(day string) bool { return kept[day] })
}

func (d *DailyCopies) count() {
	days := d.days()
	var last *time.Time
	if len(days) > 0 {
		if info, err := os.Stat(filepath.Join(d.dir, copyNamePrefix+days[0]+copyExtension)); err == nil {
			moment := info.ModTime().UTC()
			last = &moment
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.status.Count, d.status.LastAt = len(days), last
}
