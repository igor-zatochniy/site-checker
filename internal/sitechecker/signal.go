package sitechecker

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// A bot or a nightly backup has no address that somebody could open from
// outside. It reports by itself: it calls a secret address of this program
// again and again, and people get a message when the calls stay away. Such a
// monitor stands on the list among the sites, with a name instead of an address.

const (
	signalScheme = "signal:"
	signalRoute  = "/ping/"

	signalIntervalSeconds = 60
	signalTimeoutSeconds  = 5
	shortestSignalWait    = 5 * 60
	longestSignalWait     = 31 * 24 * 60 * 60
	longestSignalName     = 60
	longestSignalProblem  = 200

	errNoSignal      = "no signal"
	errSignalProblem = "reported: "
)

var (
	errUnknownSignal      = errors.New("no program has this address")
	errSignalsUnsupported = errors.New("signals work with STORAGE_TYPE=file")
)

// MonitorSignal is what a monitor without an address knows about its calls.
type MonitorSignal struct {
	// Code ends the address that the program calls. Whoever knows it can pretend
	// that the program is fine.
	Code string `json:"code"`
	// WaitSeconds is how long it may be silent before people get a message.
	WaitSeconds int       `json:"wait_seconds"`
	LastAt      time.Time `json:"last_at,omitzero"`
	// Problem is what the program said about itself in its last call.
	Problem      string    `json:"problem,omitempty"`
	ProblemSince time.Time `json:"problem_since,omitzero"`
	// ResumedAt is the end of the last pause. Silence during a pause is fine.
	ResumedAt time.Time `json:"resumed_at,omitzero"`
}

type SignalInput struct {
	Name        string `json:"name"`
	WaitSeconds int    `json:"wait_seconds"`
}

// SignalRepository is implemented by storage that takes signals.
type SignalRepository interface {
	CreateSignal(ctx context.Context, input SignalInput) (Monitor, error)
	UpdateSignal(ctx context.Context, id string, input SignalInput) (Monitor, error)
	ReceiveSignal(ctx context.Context, code, problem string) error
}

func isSignal(address string) bool { return strings.HasPrefix(address, signalScheme) }

func (input SignalInput) check() (SignalInput, error) {
	input.Name = strings.Join(strings.Fields(input.Name), " ")
	size := utf8.RuneCountInString(input.Name)
	if size < 1 || size > longestSignalName || strings.ContainsFunc(input.Name, unicode.IsControl) || !utf8.ValidString(input.Name) {
		return input, fmt.Errorf("%w: name must have 1 to %d characters", ErrInvalidMonitor, longestSignalName)
	}
	if input.WaitSeconds < shortestSignalWait || input.WaitSeconds > longestSignalWait {
		return input, fmt.Errorf("%w: wait_seconds must be between %d and %d", ErrInvalidMonitor, shortestSignalWait, longestSignalWait)
	}
	return input, nil
}

// silentAfter is when a silence starts to count. An outage needs several
// failed looks in a row, so the first one comes earlier, and the message goes
// out when the whole wait is over.
func (s MonitorSignal) silentAfter(failuresOfOutage int) time.Duration {
	wait := time.Duration(s.WaitSeconds) * time.Second
	return max(wait-time.Duration(max(1, failuresOfOutage)-1)*signalIntervalSeconds*time.Second, wait/2)
}

// applyToSignal keeps what makes sense without an address.
func (patch MonitorPatch) applyToSignal(monitor Monitor) (Monitor, error) {
	if patch.URL != nil || patch.IntervalSeconds != nil || patch.TimeoutSeconds != nil || patch.ExpectedStatus != nil || patch.ExpectedText != nil || patch.SlowAfterMS != nil {
		return Monitor{}, fmt.Errorf("%w: a signal has a name and a wait, nothing else to check", ErrInvalidMonitor)
	}
	if patch.ClientLanguage != nil {
		if *patch.ClientLanguage != "" && languageOf(*patch.ClientLanguage) == nil {
			return Monitor{}, fmt.Errorf("%w: client_language is not supported", ErrInvalidMonitor)
		}
		monitor.ClientLanguage = *patch.ClientLanguage
	}
	return monitor, nil
}

// resumed starts the wait again. The program may have been off on purpose.
func (m *Monitor) resumed(now time.Time) {
	if m.Signal != nil {
		signal := *m.Signal
		signal.ResumedAt = now
		m.Signal = &signal
	}
}

func (s *MonitorStore) CreateSignal(input SignalInput) (Monitor, error) {
	input, err := input.check()
	if err != nil {
		return Monitor{}, err
	}
	now := time.Now().UTC()
	monitor := Monitor{
		ID: newMonitorID(), URL: signalScheme + input.Name, IntervalSeconds: signalIntervalSeconds, TimeoutSeconds: signalTimeoutSeconds,
		ExpectedStatus: http.StatusOK, Status: monitorStatusActive, Enabled: true, NextCheckAt: now, CreatedAt: now, UpdatedAt: now,
		Signal: &MonitorSignal{Code: strings.ToLower(rand.Text()), WaitSeconds: input.WaitSeconds},
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byURL[monitor.URL]; exists {
		return Monitor{}, ErrMonitorExists
	}
	s.byID[monitor.ID], s.byURL[monitor.URL] = monitor, monitor.ID
	return monitor, nil
}

func (s *MonitorStore) UpdateSignal(id string, input SignalInput) (Monitor, error) {
	input, err := input.check()
	if err != nil {
		return Monitor{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	monitor, exists := s.byID[id]
	if !exists || monitor.Signal == nil {
		return Monitor{}, ErrMonitorNotFound
	}
	address := signalScheme + input.Name
	if existing, taken := s.byURL[address]; taken && existing != id {
		return Monitor{}, ErrMonitorExists
	}
	delete(s.byURL, monitor.URL)
	now := time.Now().UTC()
	signal := *monitor.Signal
	signal.WaitSeconds = input.WaitSeconds
	monitor.URL, monitor.Signal, monitor.UpdatedAt = address, &signal, now
	if monitor.Enabled {
		monitor.NextCheckAt = now
	}
	s.byID[id], s.byURL[address] = monitor, id
	return monitor, nil
}

// ReceiveSignal writes down a call. If it changes the picture, the next look
// comes at once.
func (s *MonitorStore) ReceiveSignal(code, problem string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, monitor := range s.byID {
		if monitor.Signal == nil || monitor.Signal.Code != code {
			continue
		}
		signal := *monitor.Signal
		if monitor.Enabled && (signal.LastAt.IsZero() || (problem == "") != (monitor.LastError == "")) {
			monitor.NextCheckAt = now
		}
		switch {
		case problem == "":
			signal.ProblemSince = time.Time{}
		case signal.Problem == "":
			signal.ProblemSince = now
		}
		signal.LastAt, signal.Problem = now, problem
		monitor.Signal = &signal
		s.byID[id] = monitor
		return nil
	}
	return errUnknownSignal
}

func (r *InMemoryMonitorRepository) CreateSignal(_ context.Context, input SignalInput) (Monitor, error) {
	return r.store.CreateSignal(input)
}

func (r *InMemoryMonitorRepository) UpdateSignal(_ context.Context, id string, input SignalInput) (Monitor, error) {
	return r.store.UpdateSignal(id, input)
}

func (r *InMemoryMonitorRepository) ReceiveSignal(_ context.Context, code, problem string) error {
	return r.store.ReceiveSignal(code, problem, time.Now().UTC())
}

func (r *FileMonitorRepository) CreateSignal(ctx context.Context, input SignalInput) (Monitor, error) {
	monitor, err := r.InMemoryMonitorRepository.CreateSignal(ctx, input)
	return monitor, r.saveAfter(err)
}

func (r *FileMonitorRepository) UpdateSignal(ctx context.Context, id string, input SignalInput) (Monitor, error) {
	monitor, err := r.InMemoryMonitorRepository.UpdateSignal(ctx, id, input)
	return monitor, r.saveAfter(err)
}

func (r *FileMonitorRepository) ReceiveSignal(ctx context.Context, code, problem string) error {
	err := r.InMemoryMonitorRepository.ReceiveSignal(ctx, code, problem)
	if err == nil {
		nudge(r.changed)
	}
	return err
}

// lookAtSignal is the check of a monitor without an address. The second value
// is false before the first signal: until then there is nothing to miss.
func (s *MonitorService) lookAtSignal(monitor Monitor, now time.Time) (CheckResult, bool) {
	signal := *monitor.Signal
	result := CheckResult{MonitorID: monitor.ID, URL: monitor.URL, CheckedAt: now}
	switch {
	case signal.LastAt.IsZero():
		return result, false
	case signal.Problem != "":
		result.Error, result.FailingSince = errSignalProblem+signal.Problem, signal.ProblemSince
	case s.silence(signal, now) >= signal.silentAfter(s.failuresOfOutage()):
		result.Error, result.FailingSince = errNoSignal, signal.LastAt
	default:
		result.Healthy = true
	}
	return result, true
}

// silence leaves out the time when this program itself could not hear anything.
func (s *MonitorService) silence(signal MonitorSignal, now time.Time) time.Duration {
	from := signal.LastAt
	if signal.ResumedAt.After(from) {
		from = signal.ResumedAt
	}
	silence := now.Sub(from)
	for _, absence := range s.absences.Between(from, now) {
		silence -= absence.To.Sub(absence.From)
	}
	return silence
}

func (h *APIHandler) signals() (SignalRepository, bool) {
	repo, ok := h.service.repo.(SignalRepository)
	return repo, ok
}

func (h *APIHandler) registerSignals(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/signals", h.requireAPIKey(h.saveSignal))
	mux.HandleFunc("PUT /api/v1/signals/{id}", h.requireAPIKey(h.saveSignal))
	// The code is the key, so that one line of a script is enough.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		mux.HandleFunc(method+" "+signalRoute+"{code}", h.receiveSignal)
		mux.HandleFunc(method+" "+signalRoute+"{code}/fail", h.receiveSignal)
	}
}

func (h *APIHandler) saveSignal(w http.ResponseWriter, r *http.Request) {
	repo, ok := h.signals()
	if !ok {
		writeAPIError(w, http.StatusConflict, "signals_unsupported", errSignalsUnsupported.Error())
		return
	}
	var input SignalInput
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	id, status := r.PathValue("id"), http.StatusOK
	var monitor Monitor
	var err error
	if id == "" {
		status = http.StatusCreated
		if monitor, err = repo.CreateSignal(r.Context(), input); err == nil {
			h.service.metrics.AdjustTotalLinks(1)
		}
	} else {
		monitor, err = repo.UpdateSignal(r.Context(), id, input)
	}
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, status, monitor)
}

// receiveSignal takes a call from a program. A call to /fail says that the
// program runs, but something is wrong, and its body may say what.
func (h *APIHandler) receiveSignal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	repo, ok := h.signals()
	if !ok {
		writeAPIError(w, http.StatusNotFound, "signal_not_found", errUnknownSignal.Error())
		return
	}
	problem := ""
	if strings.HasSuffix(r.URL.Path, "/fail") {
		body, err := io.ReadAll(io.LimitReader(r.Body, 4*longestSignalProblem))
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_body", "the body cannot be read")
			return
		}
		problem = signalProblem(string(body))
	}
	// The address is a secret, so neither the log nor the answer repeats it.
	if err := repo.ReceiveSignal(r.Context(), r.PathValue("code"), problem); err != nil {
		writeAPIError(w, http.StatusNotFound, "signal_not_found", errUnknownSignal.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// signalProblem makes one short line of what a program says.
func signalProblem(text string) string {
	text = strings.Join(strings.Fields(storableText(text)), " ")
	letters := []rune(strings.Map(func(letter rune) rune {
		if unicode.IsControl(letter) {
			return -1
		}
		return letter
	}, text))
	if len(letters) > longestSignalProblem {
		letters = append(letters[:longestSignalProblem-1], '…')
	}
	return strings.TrimRight(cmp.Or(string(letters), "a problem without a description"), ".")
}

// withoutSignals leaves the sites. Reports for clients are about them only.
func withoutSignals(sites []SiteMonth) []SiteMonth {
	return slices.DeleteFunc(sites, func(site SiteMonth) bool { return isSignal(site.URL) })
}
