package sitechecker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const longestPersonName = 60

var (
	ErrIncidentNotFound = errors.New("incident not found")
	ErrIncidentResolved = errors.New("incident is already resolved")

	errAcknowledgementUnsupported = errors.New("configured repository does not support acknowledgement")
)

// AcknowledgementRepository remembers who takes care of an outage. People get
// no more reminders about it, only the message that the site is back.
type AcknowledgementRepository interface {
	// AcknowledgeIncident keeps the first person and the first moment. Only a
	// name that nobody gave at that moment can follow later.
	AcknowledgeIncident(ctx context.Context, id, person string) (Incident, error)
	// UnacknowledgeIncident takes it back, and the reminders go on.
	UnacknowledgeIncident(ctx context.Context, id string) (Incident, error)
	// AcknowledgeOutages takes every open outage that people heard about and
	// that began before the given time. Outages that somebody took earlier come
	// back separately.
	AcknowledgeOutages(ctx context.Context, before time.Time, person string) (taken, earlier []Incident, err error)
}

func (s *MonitorStore) acknowledgeLocked(incident Incident, person string, now time.Time) Incident {
	incident.AcknowledgedAt, incident.AcknowledgedBy, incident.UpdatedAt = now, person, now
	s.incidents[incident.ID] = incident
	s.alerts = slices.DeleteFunc(s.alerts, func(alert *storedAlert) bool {
		return alert.IncidentID == incident.ID && alert.Status == alertStatusPending && alert.AttemptCount == 0 &&
			alert.Payload.topic() == alertTopicReminder
	})
	return incident
}

func (s *MonitorStore) openIncidentLocked(id string) (Incident, error) {
	incident, exists := s.incidents[id]
	switch {
	case !exists:
		return Incident{}, ErrIncidentNotFound
	case incident.Status != incidentStatusOpen:
		return Incident{}, ErrIncidentResolved
	default:
		return incident, nil
	}
}

func (r *InMemoryMonitorRepository) AcknowledgeIncident(_ context.Context, id, person string) (Incident, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	incident, err := r.store.openIncidentLocked(id)
	if err != nil {
		return incident, err
	}
	if !incident.AcknowledgedAt.IsZero() {
		if incident.AcknowledgedBy == "" && person != "" {
			incident.AcknowledgedBy, incident.UpdatedAt = person, time.Now().UTC()
			r.store.incidents[id] = incident
		}
		return incident, nil
	}
	return r.store.acknowledgeLocked(incident, person, time.Now().UTC()), nil
}

func (r *InMemoryMonitorRepository) UnacknowledgeIncident(_ context.Context, id string) (Incident, error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	incident, err := r.store.openIncidentLocked(id)
	if err != nil {
		return Incident{}, err
	}
	incident.AcknowledgedAt, incident.AcknowledgedBy, incident.UpdatedAt = time.Time{}, "", time.Now().UTC()
	r.store.incidents[id] = incident
	return incident, nil
}

func (r *InMemoryMonitorRepository) AcknowledgeOutages(_ context.Context, before time.Time, person string) (taken, earlier []Incident, err error) {
	r.store.mu.Lock()
	defer r.store.mu.Unlock()
	now := time.Now().UTC()
	for _, id := range r.store.openIncidentByMonitor {
		incident := r.store.incidents[id]
		switch {
		case incident.AlertCount == 0 || incident.FirstFailureAt.After(before):
		case !incident.AcknowledgedAt.IsZero():
			earlier = append(earlier, incident)
		default:
			taken = append(taken, r.store.acknowledgeLocked(incident, person, now))
		}
	}
	return taken, earlier, nil
}

func (r *FileMonitorRepository) AcknowledgeIncident(ctx context.Context, id, person string) (Incident, error) {
	incident, err := r.InMemoryMonitorRepository.AcknowledgeIncident(ctx, id, person)
	return incident, r.saveAfter(err)
}

func (r *FileMonitorRepository) UnacknowledgeIncident(ctx context.Context, id string) (Incident, error) {
	incident, err := r.InMemoryMonitorRepository.UnacknowledgeIncident(ctx, id)
	return incident, r.saveAfter(err)
}

func (r *FileMonitorRepository) AcknowledgeOutages(ctx context.Context, before time.Time, person string) (taken, earlier []Incident, err error) {
	taken, earlier, err = r.InMemoryMonitorRepository.AcknowledgeOutages(ctx, before, person)
	return taken, earlier, r.saveAfter(err)
}

func (s *MonitorService) acknowledgements() (AcknowledgementRepository, error) {
	repo, ok := s.repo.(AcknowledgementRepository)
	if !ok {
		return nil, errAcknowledgementUnsupported
	}
	return repo, nil
}

// personIn reads the name of whoever takes care of an incident. It may be
// left out, and so may the whole body.
func personIn(r *http.Request) (string, error) {
	var input struct {
		AcknowledgedBy string `json:"acknowledged_by"`
	}
	if err := decodeJSON(r, &input); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	person := strings.TrimSpace(input.AcknowledgedBy)
	if utf8.RuneCountInString(person) > longestPersonName || strings.ContainsFunc(person, unicode.IsControl) {
		return "", errors.New("acknowledged_by must have up to 60 characters in one line")
	}
	return person, nil
}

func (h *APIHandler) acknowledgeIncident(w http.ResponseWriter, r *http.Request) {
	repo, err := h.service.acknowledgements()
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	var incident Incident
	if id := r.PathValue("id"); r.Method == http.MethodDelete {
		incident, err = repo.UnacknowledgeIncident(r.Context(), id)
	} else {
		person, inputErr := personIn(r)
		if inputErr != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_json", inputErr.Error())
			return
		}
		incident, err = repo.AcknowledgeIncident(r.Context(), id, person)
	}
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, incident)
}
