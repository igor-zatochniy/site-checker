package sitechecker

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"time"
)

const (
	copyFormat     = 1
	copyExtension  = ".sitechecker"
	copyAboutName  = "about.json"
	serverCopyName = "server.env"
	checksFolder   = "checks"

	// Nobody has so many checks. Only a file made to fill the disk is larger.
	largestCopyContent = 4 << 30

	importNewFolder    = "import.new"
	importReadyFolder  = "import.ready"
	beforeImportFolder = "before-import"
)

var (
	errNewerCopy     = errors.New("a newer version of Site Checker made this copy, install that version first")
	errCopyBusy      = errors.New("another copy is being made or loaded, try again in a minute")
	importedNames    = []string{stateBackupFileName, stateFileName, settingsFileName, absenceFileName, clientsFileName, workFileName, reportsFolder, checksFolder}
	copiedReportName = regexp.MustCompile(`^` + reportsFolder + `/\d{4}-\d{2}\.json$`)
	copiedChecksName = regexp.MustCompile(`^` + checksFolder + `/\d{4}-\d{2}-\d{2}\` + journalExtension + `$`)
)

// CopyAbout says what is in a copy.
type CopyAbout struct {
	Format    int       `json:"format"`
	CreatedAt time.Time `json:"created_at"`
	Program   string    `json:"program"`
	Sites     int       `json:"sites"`
}

// DataKeeper saves everything that the program knows into one sealed file and
// puts such a file in place of the present data.
type DataKeeper struct {
	repo         *FileMonitorRepository
	service      *MonitorService
	absences     *AbsenceLog
	alerts       *AlertSettings
	heartbeat    *Heartbeat
	reports      *Reports
	clients      *Clients
	desktop      bool
	version      string
	logger       *slog.Logger
	passwordCost byte // sealedCost except in tests
	busy         sync.Mutex
}

// Write makes a copy of the running program: nothing stops for it. The settings
// of the server go along if there are any.
func (k *DataKeeper) Write(to io.Writer, password, serverSettings string, now time.Time) error {
	state, err := k.repo.store.encodeState(now.UTC())
	if err != nil {
		return fmt.Errorf("encode sites: %w", err)
	}
	about, err := json.Marshal(CopyAbout{Format: copyFormat, CreatedAt: now.UTC(), Program: k.version, Sites: k.repo.store.Count()})
	if err != nil {
		return err
	}
	sealed, err := newSealedWriter(to, password, cmp.Or(k.passwordCost, sealedCost))
	if err != nil {
		return err
	}
	packed := gzip.NewWriter(sealed)
	archive := tar.NewWriter(packed)
	add := func(name string, size int64, content io.Reader) error {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: size, ModTime: now}); err != nil {
			return err
		}
		_, err := io.CopyN(archive, content, size)
		return err
	}
	for _, file := range []struct {
		name    string
		content []byte
	}{{copyAboutName, about}, {stateFileName, state}, {serverCopyName, []byte(serverSettings)}} {
		if len(file.content) == 0 {
			continue
		}
		if err := add(file.name, int64(len(file.content)), bytes.NewReader(file.content)); err != nil {
			return err
		}
	}
	names := []string{settingsFileName, absenceFileName, clientsFileName, workFileName}
	reports, err := filepath.Glob(filepath.Join(k.repo.dir, reportsFolder, "????-??.json"))
	if err != nil {
		return err
	}
	for _, report := range reports {
		names = append(names, path.Join(reportsFolder, filepath.Base(report)))
	}
	for _, name := range names {
		content, err := os.ReadFile(filepath.Join(k.repo.dir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if err := add(name, int64(len(content)), bytes.NewReader(content)); err != nil {
			return err
		}
	}
	if err := k.repo.journal.each(func(name string, size int64, content io.Reader) error {
		return add(path.Join(checksFolder, name), size, content)
	}); err != nil {
		return err
	}
	return errors.Join(archive.Close(), packed.Close(), sealed.Close())
}

// unpackCopy puts the files of a copy into an empty folder. It returns no error
// only if the program can start with them.
func unpackCopy(from io.Reader, password, dir string) (CopyAbout, error) {
	var about CopyAbout
	sealed, err := newSealedReader(from, password)
	if err != nil {
		return about, err
	}
	packed, err := gzip.NewReader(sealed)
	if err != nil {
		return about, copyTrouble(err)
	}
	content := &io.LimitedReader{R: packed, N: largestCopyContent}
	if err := os.MkdirAll(filepath.Join(dir, checksFolder), 0o700); err != nil {
		return about, err
	}
	archive := tar.NewReader(content)
	for {
		file, err := archive.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return about, copyTrouble(err)
		}
		// Only known names are written, so a file cannot land outside the folder.
		if file.Typeflag != tar.TypeReg || !copiedName(file.Name) {
			continue
		}
		if err := writeCopied(filepath.Join(dir, filepath.FromSlash(file.Name)), archive); err != nil {
			return about, copyTrouble(err)
		}
	}
	// The end of the file proves that nothing is missing.
	if _, err := io.Copy(io.Discard, content); err != nil {
		return about, copyTrouble(err)
	}
	if _, err := io.Copy(io.Discard, sealed); err != nil {
		return about, copyTrouble(err)
	}

	described, err := os.ReadFile(filepath.Join(dir, copyAboutName))
	if err != nil || json.Unmarshal(described, &about) != nil || about.Format < 1 {
		return about, errDamagedCopy
	}
	if about.Format > copyFormat {
		return about, errNewerCopy
	}
	state, _, err := readState(filepath.Join(dir, stateFileName))
	switch {
	case errors.Is(err, errNewerState):
		return about, errNewerCopy
	case err != nil:
		return about, fmt.Errorf("%w: %w", errDamagedCopy, err)
	}
	about.Sites = len(state.Monitors)
	if _, err := readSettings(filepath.Join(dir, settingsFileName)); err != nil {
		return about, fmt.Errorf("%w: %w", errDamagedCopy, err)
	}
	return about, nil
}

func copiedName(name string) bool {
	switch name {
	case copyAboutName, stateFileName, settingsFileName, absenceFileName, clientsFileName, workFileName, serverCopyName:
		return true
	}
	return copiedChecksName.MatchString(name) || copiedReportName.MatchString(name)
}

func writeCopied(name string, content io.Reader) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, content)
	if err == nil {
		err = file.Sync()
	}
	return errors.Join(err, file.Close())
}

// copyTrouble keeps the errors of the disk and of the password, and turns those
// of the formats inside into words for a person.
func copyTrouble(err error) error {
	var disk *fs.PathError
	if errors.As(err, &disk) || errors.Is(err, errWrongPassword) || errors.Is(err, errDamagedCopy) {
		return err
	}
	return fmt.Errorf("%w: %w", errDamagedCopy, err)
}

// Import replaces the sites, their history, and Telegram with those of a copy.
// The checks go on with the new sites at once. What was here before stays in a
// folder of its own.
func (k *DataKeeper) Import(from io.Reader, password string) (CopyAbout, error) {
	if !k.busy.TryLock() {
		return CopyAbout{}, errCopyBusy
	}
	defer k.busy.Unlock()

	staging := filepath.Join(k.repo.dir, importNewFolder)
	if err := os.RemoveAll(staging); err != nil {
		return CopyAbout{}, fmt.Errorf("prepare the folder: %w", err)
	}
	defer func() { _ = os.RemoveAll(staging) }()
	about, err := unpackCopy(from, password, staging)
	if err != nil {
		return about, err
	}
	store, err := k.stage(staging)
	if err != nil {
		return about, err
	}
	previous, err := k.exchange(staging, store)
	if err != nil {
		return about, err
	}

	for id := range previous {
		k.service.metrics.RemoveMonitor(id)
	}
	k.service.metrics.SetTotalLinks(store.Count())
	if k.alerts != nil {
		if err := k.alerts.reload(); err != nil {
			k.logger.Error("Telegram from the copy is not connected", "error", err)
		}
	}
	if err := k.service.bot.reload(); err != nil {
		k.logger.Error("The settings of the bot are not those of the copy", "error", err)
	}
	if k.heartbeat != nil {
		k.heartbeat.reload()
	}
	if k.reports != nil {
		k.reports.reload()
	}
	k.logger.Info("A copy of the data is in place", "sites", about.Sites, "made_at", about.CreatedAt, "made_by", about.Program)
	return about, nil
}

// stage prepares the unpacked files and reads them the way a start does.
func (k *DataKeeper) stage(dir string) (*MonitorStore, error) {
	state, _, err := readState(filepath.Join(dir, stateFileName))
	if err != nil {
		return nil, err
	}
	// Messages that waited when the copy was made are old news now.
	state.Alerts = settledAlerts(state.Alerts)
	content, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	if err := replaceFile(filepath.Join(dir, stateFileName), content); err != nil {
		return nil, err
	}
	absences := filepath.Join(dir, absenceFileName)
	if _, err := os.Stat(absences); errors.Is(err, fs.ErrNotExist) {
		if err := os.WriteFile(absences, []byte("{}"), 0o600); err != nil {
			return nil, err
		}
	}
	store, journal, err := loadStore(dir, state, k.repo.store.policy, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	return store, journal.Close()
}

func settledAlerts(alerts []*storedAlert) []*storedAlert {
	settled := []*storedAlert{}
	for _, alert := range alerts {
		if !alert.waiting() {
			settled = append(settled, alert)
		}
	}
	return settled
}

// exchange swaps the files and the memory while nobody writes to either. It
// returns the sites that were here before.
func (k *DataKeeper) exchange(staging string, store *MonitorStore) (map[string]Monitor, error) {
	settingsFile.Lock()
	defer settingsFile.Unlock()
	if err := k.mergeSettings(staging); err != nil {
		return nil, err
	}
	if k.reports != nil {
		k.reports.mu.Lock()
		defer k.reports.mu.Unlock()
	}
	if k.clients != nil {
		k.clients.mu.Lock()
		defer k.clients.mu.Unlock()
	}
	k.absences.mu.Lock()
	defer k.absences.mu.Unlock()
	k.repo.disk.Lock()
	defer k.repo.disk.Unlock()
	k.repo.journal.mu.Lock()
	defer k.repo.journal.mu.Unlock()
	// Windows does not move a folder with an open file.
	if err := k.repo.journal.closeLocked(); err != nil {
		return nil, fmt.Errorf("close the history: %w", err)
	}

	dir := k.repo.dir
	before := filepath.Join(dir, beforeImportFolder)
	if err := os.RemoveAll(before); err != nil {
		return nil, fmt.Errorf("remove the data from before the last import: %w", err)
	}
	brought := importedNamesIn(staging)
	if err := os.Rename(staging, filepath.Join(dir, importReadyFolder)); err != nil {
		return nil, fmt.Errorf("prepare the copy: %w", err)
	}
	if err := finishImport(dir); err != nil {
		if undoErr := undoImport(dir, brought); undoErr != nil {
			k.logger.Error("The data from before the import is not back in place", "error", undoErr)
		}
		return nil, err
	}
	previous := k.repo.store.replaceWith(store)
	if k.clients != nil {
		k.clients.reloadLocked()
	}
	k.absences.openLocked(k.repo.Watching(), k.repo.AbsencesFromChecks, time.Now())
	return previous, nil
}

// mergeSettings takes Telegram from the copy. The rest of the settings belongs
// to the computer and not to the sites.
func (k *DataKeeper) mergeSettings(staging string) error {
	path := filepath.Join(staging, settingsFileName)
	copied, err := readSettings(path)
	if err != nil {
		return err
	}
	settings, err := readSettings(filepath.Join(k.repo.dir, settingsFileName))
	if err != nil {
		return err
	}
	if copied.Telegram != nil {
		settings.Telegram = copied.Telegram
		if copied.Bot != nil {
			settings.Bot = copied.Bot
		}
	}
	// A second computer must not send the signals of the first one.
	if settings.Heartbeat == nil && !k.desktop {
		settings.Heartbeat = copied.Heartbeat
	}
	if settings.Reports == nil && copied.Reports != nil {
		settings.Reports = copied.Reports
		// The server goes on sending the reports, so this computer must not.
		settings.Reports.Send = settings.Reports.Send && !k.desktop
	}
	content, err := json.MarshalIndent(settings, "", "  ")
	if err != nil {
		return err
	}
	return replaceFile(path, content)
}

// finishImport moves the files of a prepared copy into place, and those that
// were there into another folder. It does nothing without a prepared copy, and
// after a power cut it goes on where it stopped.
func finishImport(dir string) error {
	ready, before := filepath.Join(dir, importReadyFolder), filepath.Join(dir, beforeImportFolder)
	if _, err := os.Stat(ready); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if err := os.MkdirAll(before, 0o700); err != nil {
		return err
	}
	for _, name := range importedNames {
		present, next := filepath.Join(dir, name), filepath.Join(ready, name)
		_, err := os.Stat(next)
		waiting := err == nil
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		// The spare list of sites belongs to the old data and has no successor.
		if waiting || name == stateBackupFileName {
			if err := moveIfThere(present, filepath.Join(before, name)); err != nil {
				return fmt.Errorf("set %s aside: %w", name, err)
			}
		}
		if waiting {
			if err := moveIfThere(next, present); err != nil {
				return fmt.Errorf("put %s in place: %w", name, err)
			}
		}
	}
	return os.RemoveAll(ready)
}

// importedNamesIn lists what a copy has. An older program had no clients and no
// reports, and those that are here stay then.
func importedNamesIn(dir string) []string {
	return slices.DeleteFunc(slices.Clone(importedNames), func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return errors.Is(err, fs.ErrNotExist)
	})
}

// undoImport brings the old files back if the new ones did not get into place
// while the program runs.
func undoImport(dir string, brought []string) error {
	ready, before := filepath.Join(dir, importReadyFolder), filepath.Join(dir, beforeImportFolder)
	missing := func(name string) bool {
		_, err := os.Stat(name)
		return errors.Is(err, fs.ErrNotExist)
	}
	for _, name := range importedNames {
		present, old := filepath.Join(dir, name), filepath.Join(before, name)
		moved := slices.Contains(brought, name) && missing(filepath.Join(ready, name))
		if missing(old) && !moved {
			continue
		}
		if moved {
			if err := moveIfThere(present, filepath.Join(ready, name)); err != nil {
				return err
			}
		}
		if err := moveIfThere(old, present); err != nil {
			return err
		}
	}
	return os.RemoveAll(ready)
}

// moveIfThere waits a little for an antivirus that looks into the files.
func moveIfThere(from, to string) error {
	for attempt := 0; ; attempt++ {
		err := os.Rename(from, to)
		if err == nil || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if attempt == 40 {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}
