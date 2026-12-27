package sitechecker

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	journalExtension = ".jsonl"
	journalDays      = 32
)

// journalLine is one check. The names are short because there are many lines.
type journalLine struct {
	Time       int64  `json:"t"`
	MonitorID  string `json:"m"`
	Success    bool   `json:"ok"`
	StatusCode int    `json:"s,omitempty"`
	LatencyMS  int64  `json:"ms"`
	Error      string `json:"e,omitempty"`
	Elsewhere  bool   `json:"x,omitempty"`
}

// checkJournal stores checks in one file a day, so that forgetting old checks
// means deleting old files.
type checkJournal struct {
	mu   sync.Mutex
	dir  string
	day  string
	file *os.File
}

func openCheckJournal(dir string, now time.Time, load func(CheckRecord)) (*checkJournal, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create history folder: %w", err)
	}
	journal := &checkJournal{dir: dir}
	journal.forget(now)
	entries, err := os.ReadDir(dir) // sorted by name, so by day
	if err != nil {
		return nil, fmt.Errorf("read history folder: %w", err)
	}
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != journalExtension {
			continue
		}
		if err := readJournal(filepath.Join(dir, entry.Name()), load); err != nil {
			return nil, err
		}
	}
	return journal, nil
}

func readJournal(path string, load func(CheckRecord)) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("read history: %w", err)
	}
	defer file.Close()
	monitorIDs := make(map[string]string) // one copy of each ID for all its checks
	lines := bufio.NewScanner(file)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var line journalLine
		// A power cut can leave half a line. The rest of the history is fine.
		if json.Unmarshal(lines.Bytes(), &line) != nil || line.Time <= 0 {
			continue
		}
		id, known := monitorIDs[line.MonitorID]
		if !known {
			id = line.MonitorID
			monitorIDs[id] = id
		}
		load(CheckRecord{
			ID:         "check_" + strconv.FormatInt(line.Time, 36),
			MonitorID:  id,
			StatusCode: line.StatusCode,
			LatencyMS:  line.LatencyMS,
			Error:      line.Error,
			Success:    line.Success,
			Elsewhere:  line.Elsewhere,
			CheckedAt:  time.UnixMicro(line.Time).UTC(),
		})
	}
	if err := lines.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return fmt.Errorf("read history: %w", err)
	}
	return nil
}

func (j *checkJournal) Append(record CheckRecord) error {
	content, err := json.Marshal(journalLine{
		Time: record.CheckedAt.UnixMicro(), MonitorID: record.MonitorID, Success: record.Success,
		StatusCode: record.StatusCode, LatencyMS: record.LatencyMS, Error: record.Error, Elsewhere: record.Elsewhere,
	})
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.openDay(record.CheckedAt.UTC()); err != nil {
		return err
	}
	_, err = j.file.Write(append(content, '\n'))
	return err
}

func (j *checkJournal) openDay(now time.Time) error {
	day := now.Format(time.DateOnly)
	if j.file != nil && day <= j.day {
		return nil
	}
	path := filepath.Join(j.dir, day+journalExtension)
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	// Finish a line that a power cut left open, or the next one would join it.
	if info, err := file.Stat(); err == nil && info.Size() > 0 {
		last := make([]byte, 1)
		if _, err := file.ReadAt(last, info.Size()-1); err == nil && last[0] != '\n' {
			_, _ = file.Write([]byte{'\n'})
		}
	}
	if j.file != nil {
		_ = j.file.Close()
		j.forget(now)
	}
	j.file, j.day = file, day
	return nil
}

func (j *checkJournal) forget(now time.Time) {
	oldest := now.AddDate(0, 0, -journalDays).Format(time.DateOnly)
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		day, isJournal := strings.CutSuffix(entry.Name(), journalExtension)
		if _, err := time.Parse(time.DateOnly, day); isJournal && err == nil && day < oldest {
			_ = os.Remove(filepath.Join(j.dir, entry.Name()))
		}
	}
}

// each shows the files of all days up to their present ends. New checks may
// come in the meantime.
func (j *checkJournal) each(show func(name string, size int64, content io.Reader) error) error {
	type dayFile struct {
		name string
		size int64
	}
	var days []dayFile
	j.mu.Lock()
	entries, err := os.ReadDir(j.dir)
	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != journalExtension {
			continue
		}
		if info, err := entry.Info(); err == nil {
			days = append(days, dayFile{entry.Name(), info.Size()})
		}
	}
	j.mu.Unlock()
	if err != nil {
		return fmt.Errorf("read history folder: %w", err)
	}
	for _, day := range days {
		file, err := os.Open(filepath.Join(j.dir, day.name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // its time was over a moment ago
		}
		if err != nil {
			return fmt.Errorf("read history: %w", err)
		}
		err = show(day.name, day.size, file)
		_ = file.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func (j *checkJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.closeLocked()
}

func (j *checkJournal) closeLocked() error {
	if j.file == nil {
		return nil
	}
	err := j.file.Close()
	j.file = nil
	return err
}
