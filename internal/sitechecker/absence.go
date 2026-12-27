package sitechecker

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"
)

// A program on somebody's own computer sleeps when the computer sleeps. "All
// up" says nothing about those hours, so the program remembers them and the
// panel shows them.

const (
	absenceFileName  = "absences.json"
	absenceTick      = 10 * time.Second
	absenceSaveEvery = time.Minute
	// A shorter pause does not cost more than a check or two.
	shortestAbsence  = 2 * time.Minute
	absenceRetention = maxReportWindow + 24*time.Hour
	// A sleeping computer wakes up for a moment now and then. That does not make
	// two absences out of one.
	absenceJoinGap = 3 * time.Minute

	absenceAsleep  = "asleep"
	absenceClosed  = "closed"
	absenceOffline = "offline"
	absenceUnknown = "unknown"
)

// Absence is a time when nobody checked the sites.
type Absence struct {
	From   time.Time `json:"from"`
	To     time.Time `json:"to"`
	Reason string    `json:"reason"`
}

// AbsenceLog notices when the checks stand still.
type AbsenceLog struct {
	mu           sync.Mutex
	path         string
	logger       *slog.Logger
	absences     []Absence
	seenAt       time.Time
	savedAt      time.Time
	offlineSince time.Time
}

type storedAbsences struct {
	SeenAt   time.Time `json:"seen_at"`
	Absences []Absence `json:"absences"`
}

// OpenAbsenceLog reads the log and adds the time since the last run. A program
// that did not keep a log before learns about its past from the checks.
func OpenAbsenceLog(path string, watching bool, fromChecks func(now time.Time) []Absence, now time.Time, logger *slog.Logger) *AbsenceLog {
	log := &AbsenceLog{path: path, logger: logger}
	log.openLocked(watching, fromChecks, now)
	return log
}

func (l *AbsenceLog) openLocked(watching bool, fromChecks func(now time.Time) []Absence, now time.Time) {
	l.absences, l.offlineSince = nil, time.Time{}
	l.seenAt, l.savedAt = now.UTC(), now
	content, err := os.ReadFile(l.path)
	var stored storedAbsences
	if err == nil {
		err = json.Unmarshal(content, &stored)
	}
	switch {
	case err == nil:
		l.absences = stored.Absences
		if watching && !stored.SeenAt.IsZero() {
			l.addLocked(stored.SeenAt, now, absenceClosed)
		}
	case errors.Is(err, fs.ErrNotExist):
		l.absences = fromChecks(now)
	default:
		l.logger.Warn("The log of absences cannot be read, a new one begins", "error", err)
		l.absences = fromChecks(now)
	}
	l.saveLocked(now)
}

// Run looks at the clock until the context ends. Watching tells whether there
// is anything to check, and offline whether this computer has no internet.
func (l *AbsenceLog) Run(ctx context.Context, watching, offline func() bool) {
	ticker := time.NewTicker(absenceTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			l.mu.Lock()
			l.saveLocked(time.Now())
			l.mu.Unlock()
			return
		case <-ticker.C:
			l.look(time.Now(), watching(), offline())
		}
	}
}

func (l *AbsenceLog) look(now time.Time, watching, offline bool) {
	// The monotonic clock may stand still while the computer sleeps.
	now = now.Round(0).UTC()
	l.mu.Lock()
	defer l.mu.Unlock()
	slept := now.Sub(l.seenAt) >= shortestAbsence
	if (slept || !offline) && !l.offlineSince.IsZero() {
		end := now
		if slept {
			end = l.seenAt
		}
		l.addLocked(l.offlineSince, end, absenceOffline)
		l.offlineSince = time.Time{}
	}
	if slept && watching {
		l.addLocked(l.seenAt, now, absenceAsleep)
	}
	if offline && watching && l.offlineSince.IsZero() {
		l.offlineSince = now
	}
	l.seenAt = now
	if slept || now.Sub(l.savedAt) >= absenceSaveEvery {
		l.saveLocked(now)
	}
}

func (l *AbsenceLog) addLocked(from, to time.Time, reason string) {
	from, to = from.Round(0).UTC(), to.Round(0).UTC()
	if to.Sub(from) < shortestAbsence {
		return
	}
	if last := len(l.absences) - 1; last >= 0 && l.absences[last].Reason == reason && from.Sub(l.absences[last].To) <= absenceJoinGap {
		l.absences[last].To = to
		return
	}
	l.absences = append(l.absences, Absence{From: from, To: to, Reason: reason})
}

func (l *AbsenceLog) saveLocked(now time.Time) {
	l.savedAt = now.Round(0)
	l.absences = slices.DeleteFunc(l.absences, func(absence Absence) bool { return now.Sub(absence.To) > absenceRetention })
	content, err := json.Marshal(storedAbsences{SeenAt: l.seenAt, Absences: l.absences})
	if err == nil {
		err = replaceFile(l.path, content)
	}
	if err != nil {
		l.logger.Warn("Failed to save the log of absences", "error", err)
	}
}

// Between returns the absences within a period, cut to its ends.
func (l *AbsenceLog) Between(from, to time.Time) []Absence {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	all := l.absences
	if !l.offlineSince.IsZero() && l.seenAt.Sub(l.offlineSince) >= shortestAbsence {
		all = append(slices.Clone(all), Absence{From: l.offlineSince, To: l.seenAt, Reason: absenceOffline})
	}
	found := []Absence{}
	for _, absence := range all {
		if absence.From.Before(from) {
			absence.From = from
		}
		if absence.To.After(to) {
			absence.To = to
		}
		if absence.From.Before(absence.To) {
			found = append(found, absence)
		}
	}
	return found
}

// Watching reports whether there is at least one site to check.
func (r *InMemoryMonitorRepository) Watching() bool {
	r.store.mu.RLock()
	defer r.store.mu.RUnlock()
	for _, monitor := range r.store.byID {
		if monitor.Enabled {
			return true
		}
	}
	return false
}

// AbsencesFromChecks finds the times without a single check of any site.
func (r *InMemoryMonitorRepository) AbsencesFromChecks(now time.Time) []Absence {
	r.store.mu.RLock()
	defer r.store.mu.RUnlock()
	var moments []time.Time
	var quickestRound time.Duration
	for _, monitor := range r.store.byID {
		if !monitor.Enabled {
			continue
		}
		round := time.Duration(monitor.IntervalSeconds*2+monitor.TimeoutSeconds+90) * time.Second
		if quickestRound == 0 || round < quickestRound {
			quickestRound = round
		}
		for _, check := range r.store.checks[monitor.ID] {
			moments = append(moments, check.CheckedAt)
		}
	}
	absences := []Absence{}
	if len(moments) == 0 {
		return absences
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = append(moments, now.UTC())
	for index, moment := range moments[1:] {
		if before := moments[index]; moment.Sub(before) > quickestRound {
			absences = append(absences, Absence{From: before, To: moment, Reason: absenceUnknown})
		}
	}
	return absences
}

// WatchAbsences makes the service tell when nobody checked the sites. Call it
// before the API starts.
func (s *MonitorService) WatchAbsences(log *AbsenceLog) {
	s.absences = log
}
