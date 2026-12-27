package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	overviewWindow       = 7 * 24 * time.Hour
	overviewRecentChecks = 30
	defaultReportWindow  = 7 * 24 * time.Hour
	maxReportWindow      = 92 * 24 * time.Hour
	defaultReportBuckets = 56
	maxReportBuckets     = 120
	maxReportMonitors    = 500
)

var errPanelUnsupported = errors.New("configured repository does not support overview queries")

// CheckPoint is a check reduced to what a chart needs.
type CheckPoint struct {
	CheckedAt  time.Time `json:"checked_at"`
	Success    bool      `json:"success"`
	StatusCode int       `json:"status_code"`
	LatencyMS  int64     `json:"latency_ms"`
}

// PeriodStats covers checks recorded within one period. The average latency
// counts successful checks only, so timeouts do not distort it.
type PeriodStats struct {
	ChecksTotal      int     `json:"checks_total"`
	FailedChecks     int     `json:"failed_checks"`
	UptimePercent    float64 `json:"uptime_percent"`
	AverageLatencyMS float64 `json:"average_latency_ms"`
}

func newPeriodStats(total, failed int, averageLatency float64) PeriodStats {
	stats := PeriodStats{ChecksTotal: total, FailedChecks: failed, AverageLatencyMS: averageLatency}
	if total > 0 {
		stats.UptimePercent = float64(total-failed) / float64(total) * 100
	}
	return stats
}

type MonitorOverview struct {
	Monitor      Monitor      `json:"monitor"`
	Stats        PeriodStats  `json:"stats"`
	RecentChecks []CheckPoint `json:"recent_checks"`
	OpenIncident *Incident    `json:"open_incident,omitempty"`
}

type ReportQuery struct {
	From       time.Time
	To         time.Time
	Buckets    int
	MonitorIDs []string
}

type MonitorReport struct {
	Monitor   Monitor       `json:"monitor"`
	Stats     PeriodStats   `json:"stats"`
	Buckets   []PeriodStats `json:"buckets"`
	Incidents []Incident    `json:"incidents"`
}

// OverviewRepository answers the questions a person asks about many monitors
// at once, so that the panel does not need a request per monitor.
type OverviewRepository interface {
	Overview(ctx context.Context, since time.Time, recentChecks, offset, limit int) ([]MonitorOverview, int, error)
	MonitorIncidents(ctx context.Context, id string, offset, limit int) ([]Incident, int, error)
	Report(ctx context.Context, query ReportQuery) ([]MonitorReport, error)
}

const (
	alertStuckAfter    = 2 * time.Minute
	alertTroubleWindow = 24 * time.Hour
)

// AlertTrouble describes alerts that did not reach anyone. Without it, a
// blocked bot or a stopped dispatcher would look like a quiet day.
type AlertTrouble struct {
	Count     int       `json:"count"`
	Since     time.Time `json:"since"`
	LastError string    `json:"last_error,omitempty"`
}

// AlertTroubleRepository is implemented by storage that keeps alerts.
type AlertTroubleRepository interface {
	AlertTrouble(ctx context.Context, channels []string) (*AlertTrouble, error)
}

func (h *APIHandler) alertTrouble(ctx context.Context) (*AlertTrouble, error) {
	repo, ok := h.service.repo.(AlertTroubleRepository)
	channels := h.alerts.Get()
	if !ok || len(channels) == 0 {
		return nil, nil
	}
	return repo.AlertTrouble(ctx, slices.Collect(maps.Keys(channels)))
}

func (s *MonitorService) overviewRepository() (OverviewRepository, error) {
	repo, ok := s.repo.(OverviewRepository)
	if !ok {
		return nil, errPanelUnsupported
	}
	return repo, nil
}

func (h *APIHandler) getOverview(w http.ResponseWriter, r *http.Request) {
	offset, limit, err := pagination(r)
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_pagination", "pagination parameters are invalid", err)
		return
	}
	repo, err := h.service.overviewRepository()
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	now := time.Now().UTC()
	items, total, err := repo.Overview(r.Context(), now.Add(-overviewWindow), overviewRecentChecks, offset, limit)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []MonitorOverview{}
	}
	response := map[string]any{
		"items":        items,
		"total":        total,
		"offset":       offset,
		"limit":        limit,
		"generated_at": now,
		"window_days":  int(overviewWindow / (24 * time.Hour)),
	}
	trouble, err := h.alertTrouble(r.Context())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if trouble != nil {
		response["alert_trouble"] = trouble
	}
	if h.service.Offline() {
		response["offline"] = true
	}
	if absences := h.service.absences.Between(now.Add(-overviewWindow), now); absences != nil {
		response["absences"] = absences
	}
	writeJSON(w, http.StatusOK, response)
}

func (h *APIHandler) listMonitorIncidents(w http.ResponseWriter, r *http.Request) {
	offset, limit, err := pagination(r)
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_pagination", "pagination parameters are invalid", err)
		return
	}
	repo, err := h.service.overviewRepository()
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	items, total, err := repo.MonitorIncidents(r.Context(), r.PathValue("id"), offset, limit)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []Incident{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
}

func (h *APIHandler) getReport(w http.ResponseWriter, r *http.Request) {
	query, err := parseReportQuery(r.URL.Query(), time.Now().UTC())
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_report", err.Error(), err)
		return
	}
	repo, err := h.service.overviewRepository()
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	items, err := repo.Report(r.Context(), query)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []MonitorReport{}
	}
	response := map[string]any{
		"from":  query.From,
		"to":    query.To,
		"items": items,
	}
	if absences := h.service.absences.Between(query.From, query.To); absences != nil {
		response["absences"] = absences
	}
	writeJSON(w, http.StatusOK, response)
}

func parseReportQuery(values url.Values, now time.Time) (ReportQuery, error) {
	query := ReportQuery{To: now, Buckets: defaultReportBuckets}
	var err error
	if raw := values.Get("to"); raw != "" {
		if query.To, err = time.Parse(time.RFC3339, raw); err != nil {
			return ReportQuery{}, errors.New("to must be an RFC 3339 time")
		}
	}
	query.From = query.To.Add(-defaultReportWindow)
	if raw := values.Get("from"); raw != "" {
		if query.From, err = time.Parse(time.RFC3339, raw); err != nil {
			return ReportQuery{}, errors.New("from must be an RFC 3339 time")
		}
	}
	query.From, query.To = query.From.UTC(), query.To.UTC()
	if !query.From.Before(query.To) {
		return ReportQuery{}, errors.New("from must be earlier than to")
	}
	if query.To.Sub(query.From) > maxReportWindow {
		return ReportQuery{}, fmt.Errorf("a report must not cover more than %d days", int(maxReportWindow/(24*time.Hour)))
	}
	if raw := values.Get("buckets"); raw != "" {
		query.Buckets, err = strconv.Atoi(raw)
		if err != nil || query.Buckets < 1 || query.Buckets > maxReportBuckets {
			return ReportQuery{}, fmt.Errorf("buckets must be between 1 and %d", maxReportBuckets)
		}
	}
	for _, id := range values["monitor_id"] {
		if id = strings.TrimSpace(id); id != "" {
			query.MonitorIDs = append(query.MonitorIDs, id)
		}
	}
	if len(query.MonitorIDs) > maxReportMonitors {
		return ReportQuery{}, fmt.Errorf("a report must not cover more than %d monitors", maxReportMonitors)
	}
	return query, nil
}
