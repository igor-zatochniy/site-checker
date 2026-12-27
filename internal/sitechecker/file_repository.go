package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

const (
	stateFileName       = "sites.json"
	stateBackupFileName = "sites.backup.json"
	stateVersion        = 1

	stateSaveInterval = 10 * time.Second

	// One check a minute for as long as the journal goes back, so that a monthly
	// report is complete even some hours after the end of the month.
	fileHistoryLimit = journalDays * 24 * 60
)

// storedState is everything except checks. It is small, so each save writes it
// as a whole; checks go to a journal that only grows.
type storedState struct {
	Version   int             `json:"version"`
	SavedAt   time.Time       `json:"saved_at"`
	Monitors  []storedMonitor `json:"monitors"`
	Incidents []Incident      `json:"incidents"`
	Alerts    []*storedAlert  `json:"alerts"`
}

// storedMonitor is a site with the messages that people already got about it.
type storedMonitor struct {
	Monitor
	Sent sentWarnings `json:"sent_warnings,omitzero"`
}

// UnmarshalJSON gives a site from before v0.6.0 the usual limit for slow
// answers.
func (m *storedMonitor) UnmarshalJSON(content []byte) error {
	type plain storedMonitor
	site := plain{Monitor: Monitor{SlowAfterMS: defaultSlowAfterMS}}
	if err := json.Unmarshal(content, &site); err != nil {
		return err
	}
	*m = storedMonitor(site)
	return nil
}

// FileMonitorRepository keeps monitors in memory and on disk. It serves one
// process on one computer, where PostgreSQL would be too much to install.
type FileMonitorRepository struct {
	*InMemoryMonitorRepository
	dir     string
	logger  *slog.Logger
	journal *checkJournal
	changed chan struct{}
	urgent  chan struct{}
	stop    chan struct{}
	saver   sync.WaitGroup
	closed  sync.Once
	disk    sync.Mutex // held while the files of the sites change
}

func OpenFileMonitorRepository(dir string, policy *NetworkPolicy, logger *slog.Logger) (*FileMonitorRepository, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create data folder: %w", err)
	}
	state, err := loadState(dir, logger)
	if err != nil {
		return nil, err
	}
	store, journal, err := loadStore(dir, state, policy, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	repo := &FileMonitorRepository{
		InMemoryMonitorRepository: NewInMemoryMonitorRepositoryFromStore(store),
		dir:                       dir,
		logger:                    logger,
		journal:                   journal,
		changed:                   make(chan struct{}, 1),
		urgent:                    make(chan struct{}, 1),
		stop:                      make(chan struct{}),
	}
	repo.saver.Go(repo.keepSaving)
	return repo, nil
}

// loadStore puts the sites and the checks from a folder into memory.
func loadStore(dir string, state storedState, policy *NetworkPolicy, now time.Time) (*MonitorStore, *checkJournal, error) {
	store := NewMonitorStore(policy)
	store.historyLimit = fileHistoryLimit
	store.restore(state, now)
	journal, err := openCheckJournal(filepath.Join(dir, checksFolder), now, func(record CheckRecord) {
		if _, known := store.byID[record.MonitorID]; known {
			store.checks[record.MonitorID] = append(store.checks[record.MonitorID], record)
		}
	})
	return store, journal, err
}

// Close writes the last changes.
func (r *FileMonitorRepository) Close() {
	r.closed.Do(func() {
		close(r.stop)
		r.saver.Wait()
		if err := r.save(); err != nil {
			r.logger.Error("Failed to save the sites", "error", err)
		}
		if err := r.journal.Close(); err != nil {
			r.logger.Error("Failed to close the history", "error", err)
		}
	})
}

func (r *FileMonitorRepository) Create(ctx context.Context, input MonitorInput) (Monitor, error) {
	monitor, err := r.InMemoryMonitorRepository.Create(ctx, input)
	return monitor, r.saveAfter(err)
}

func (r *FileMonitorRepository) Update(ctx context.Context, id string, patch MonitorPatch) (Monitor, error) {
	monitor, err := r.InMemoryMonitorRepository.Update(ctx, id, patch)
	return monitor, r.saveAfter(err)
}

func (r *FileMonitorRepository) Delete(ctx context.Context, id string) error {
	return r.saveAfter(r.InMemoryMonitorRepository.Delete(ctx, id))
}

func (r *FileMonitorRepository) AddCheck(ctx context.Context, record CheckRecord, lease ProcessingLease, alertPolicy AlertPolicy) (Monitor, error) {
	monitor, err := r.InMemoryMonitorRepository.AddCheck(ctx, record, lease, alertPolicy)
	if err != nil {
		return monitor, err
	}
	if err := r.journal.Append(record); err != nil {
		r.logger.Error("Failed to write a check to the history", "error", err)
	}
	if record.Success {
		nudge(r.changed)
	} else {
		nudge(r.urgent)
	}
	return monitor, nil
}

func (r *FileMonitorRepository) MarkAlertDelivered(ctx context.Context, id, leaseToken string) error {
	return r.saveAfter(r.InMemoryMonitorRepository.MarkAlertDelivered(ctx, id, leaseToken))
}

func (r *FileMonitorRepository) MarkAlertFailed(ctx context.Context, id, leaseToken, lastError string, retryDelay time.Duration, dead bool) error {
	return r.saveAfter(r.InMemoryMonitorRepository.MarkAlertFailed(ctx, id, leaseToken, lastError, retryDelay, dead))
}

// saveAfter asks for a save as soon as possible if the change went through.
func (r *FileMonitorRepository) saveAfter(err error) error {
	if err == nil {
		nudge(r.urgent)
	}
	return err
}

func nudge(channel chan struct{}) {
	select {
	case channel <- struct{}{}:
	default:
	}
}

func (r *FileMonitorRepository) keepSaving() {
	ticker := time.NewTicker(stateSaveInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-r.urgent:
		case <-ticker.C:
			select {
			case <-r.changed:
			default:
				continue
			}
		}
		if err := r.save(); err != nil {
			r.logger.Error("Failed to save the sites, trying again soon", "error", err)
			nudge(r.changed)
		}
	}
}

func (r *FileMonitorRepository) save() error {
	r.disk.Lock()
	defer r.disk.Unlock()
	content, err := r.store.encodeState(time.Now().UTC())
	if err != nil {
		return fmt.Errorf("encode sites: %w", err)
	}
	return replaceFile(filepath.Join(r.dir, stateFileName), content)
}

func (s *MonitorStore) encodeState(now time.Time) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state := storedState{Version: stateVersion, SavedAt: now, Monitors: []storedMonitor{}, Incidents: []Incident{}, Alerts: s.alerts}
	for _, monitor := range s.byID {
		state.Monitors = append(state.Monitors, storedMonitor{Monitor: monitor, Sent: s.sent[monitor.ID]})
	}
	for _, incident := range s.incidents {
		state.Incidents = append(state.Incidents, incident)
	}
	slices.SortFunc(state.Monitors, func(a, b storedMonitor) int { return compareString(a.ID, b.ID) })
	slices.SortFunc(state.Incidents, func(a, b Incident) int { return compareString(a.ID, b.ID) })
	return json.Marshal(state)
}

func (s *MonitorStore) restore(state storedState, now time.Time) {
	for _, stored := range state.Monitors {
		monitor := stored.Monitor
		// Nobody checked anything while the program was off. The time of the last
		// change says when to start expecting results again.
		monitor.UpdatedAt = now
		s.byID[monitor.ID] = monitor
		s.byURL[monitor.URL] = monitor.ID
		s.sent[monitor.ID] = stored.Sent
	}
	slices.SortFunc(state.Incidents, func(a, b Incident) int { return a.ResolvedAt.Compare(b.ResolvedAt) })
	for _, incident := range state.Incidents {
		s.incidents[incident.ID] = incident
		if incident.Status == incidentStatusOpen {
			s.openIncidentByMonitor[incident.MonitorID] = incident.ID
		} else {
			s.rememberResolvedIncidentLocked(incident.ID)
		}
	}
	for _, alert := range state.Alerts {
		if alert.Status == alertStatusProcessing {
			alert.Status, alert.AvailableAt = alertStatusPending, now
		}
		s.alerts = append(s.alerts, alert)
	}
}

// replaceWith takes over the content of another store and returns the monitors
// that were here before. The other store must not be used afterwards.
func (s *MonitorStore) replaceWith(other *MonitorStore) map[string]Monitor {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.byID
	s.byID, s.byURL, s.checks = other.byID, other.byURL, other.checks
	s.checkJobs, s.activeJobByMonitor = other.checkJobs, other.activeJobByMonitor
	s.terminalJobOrder, s.terminalJobHead = other.terminalJobOrder, other.terminalJobHead
	s.incidents, s.openIncidentByMonitor = other.incidents, other.openIncidentByMonitor
	s.resolvedIncidentOrder, s.resolvedIncidentHead = other.resolvedIncidentOrder, other.resolvedIncidentHead
	s.processedJobs, s.processedJobOrder, s.processedJobHead = other.processedJobs, other.processedJobOrder, other.processedJobHead
	s.alerts, s.sent, s.domainLookups = other.alerts, other.sent, other.domainLookups
	return previous
}

// loadState reads the sites. A damaged file must not silently become an empty
// list, so the copy from the last start takes over and the damaged file stays.
func loadState(dir string, logger *slog.Logger) (storedState, error) {
	path, backup := filepath.Join(dir, stateFileName), filepath.Join(dir, stateBackupFileName)
	state, content, err := readState(path)
	if err == nil {
		if err := replaceFile(backup, content); err != nil {
			logger.Warn("Failed to copy the sites", "error", err)
		}
		return state, nil
	}
	if errors.Is(err, errNewerState) {
		return storedState{}, err
	}
	missing := errors.Is(err, fs.ErrNotExist)
	restored, _, backupErr := readState(backup)
	if backupErr != nil {
		if missing && errors.Is(backupErr, fs.ErrNotExist) {
			return storedState{}, nil
		}
		return storedState{}, fmt.Errorf("the file with your sites cannot be read, it was left as it is: %w", err)
	}
	if !missing {
		damaged := filepath.Join(dir, "sites.damaged-"+time.Now().Format("20060102-150405")+".json")
		if err := os.Rename(path, damaged); err != nil {
			return storedState{}, fmt.Errorf("set the damaged file aside: %w", err)
		}
	}
	logger.Warn("The file with the sites was damaged or missing, its last copy is used", "error", err)
	return restored, nil
}

var errNewerState = errors.New("the data was written by a newer version of Site Checker, install that version")

func readState(path string) (storedState, []byte, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return storedState{}, nil, err
	}
	var state storedState
	if err := json.Unmarshal(content, &state); err != nil {
		return storedState{}, nil, fmt.Errorf("read %s: %w", path, err)
	}
	if state.Version > stateVersion {
		return storedState{}, nil, errNewerState
	}
	if state.Version < 1 {
		return storedState{}, nil, fmt.Errorf("read %s: it is not a file of Site Checker", path)
	}
	return state, content, nil
}

// replaceFile swaps the whole file at once, so that a power cut leaves either
// the old or the new content, never a half.
func replaceFile(path string, content []byte) error {
	temporary := path + ".new"
	file, err := os.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = file.Write(content)
	if err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	// On Windows an antivirus or a backup program may hold the file for a moment.
	for attempt := 0; ; attempt++ {
		err = os.Rename(temporary, path)
		if err == nil || attempt == 10 {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
}
