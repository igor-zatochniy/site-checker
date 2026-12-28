package sitechecker

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

const (
	defaultPageLimit = 50
	maxPageLimit     = 100
)

type APIHandler struct {
	service        *MonitorService
	apiKey         string
	logger         *slog.Logger
	requestTimeout time.Duration
	sessions       *sessionSigner
	crossOrigin    *http.CrossOriginProtection
	panel          atomic.Pointer[PanelSettings]
	alerts         LiveAlertChannels
	alertSettings  *AlertSettings
	telegram       *TelegramClient
	keepAwake      *KeepAwake
	autostart      autostart
	keeper         *DataKeeper
	dailyCopies    *DailyCopies
	heartbeat      *Heartbeat
	reports        *Reports
	clients        *Clients
	botSettings    *BotSettings
	otherPlaces    *OtherPlaces
	wrongKeys      chan struct{}
	wrongKeyPause  time.Duration
}

func NewAPIHandler(service *MonitorService, apiKey string, logger *slog.Logger) *APIHandler {
	return NewAPIHandlerWithTimeout(service, apiKey, logger, defaultDatabaseOperationTimeout)
}

func NewAPIHandlerWithTimeout(service *MonitorService, apiKey string, logger *slog.Logger, requestTimeout time.Duration) *APIHandler {
	if requestTimeout <= 0 {
		requestTimeout = defaultDatabaseOperationTimeout
	}
	handler := &APIHandler{
		service:        service,
		apiKey:         apiKey,
		logger:         logger,
		requestTimeout: requestTimeout,
		crossOrigin:    http.NewCrossOriginProtection(),
		wrongKeys:      make(chan struct{}, wrongKeysAtOnce),
		wrongKeyPause:  wrongKeyPause,
	}
	if apiKey != "" {
		handler.sessions = newSessionSigner(apiKey)
	}
	return handler
}

// SetPanelSettings provides the non-secret settings that the panel displays.
func (h *APIHandler) SetPanelSettings(settings PanelSettings) {
	h.panel.Store(&settings)
}

// SetAlertChannels lets the API send a test message through the same channels
// that real alerts use.
func (h *APIHandler) SetAlertChannels(channels AlertChannels) {
	h.alerts.Set(channels)
}

// SetAlertSettings lets the panel connect and disconnect Telegram.
func (h *APIHandler) SetAlertSettings(settings *AlertSettings) {
	h.alertSettings = settings
}

// SetOtherPlaces lets the panel ask other countries about a site. Nil turns it
// off.
func (h *APIHandler) SetOtherPlaces(places *OtherPlaces) {
	h.otherPlaces = places
}

// SetTelegramClient lets the panel find the chat ID for a new bot.
func (h *APIHandler) SetTelegramClient(client *TelegramClient) {
	h.telegram = client
}

func (h *APIHandler) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/v1/monitors", h.requireAPIKey(h.withRequestTimeout(h.createMonitor)))
	mux.HandleFunc("GET /api/v1/monitors", h.requireAPIKey(h.withRequestTimeout(h.listMonitors)))
	mux.HandleFunc("GET /api/v1/monitors/{id}", h.requireAPIKey(h.withRequestTimeout(h.getMonitor)))
	mux.HandleFunc("PATCH /api/v1/monitors/{id}", h.requireAPIKey(h.withRequestTimeout(h.updateMonitor)))
	mux.HandleFunc("DELETE /api/v1/monitors/{id}", h.requireAPIKey(h.withRequestTimeout(h.deleteMonitor)))
	mux.HandleFunc("GET /api/v1/monitors/{id}/checks", h.requireAPIKey(h.withRequestTimeout(h.listChecks)))
	mux.HandleFunc("POST /api/v1/monitors/{id}/check", h.requireAPIKey(h.withRequestTimeout(h.runManualCheck)))
	mux.HandleFunc("POST /api/v1/monitors/{id}/elsewhere", h.requireAPIKey(h.withRequestTimeout(h.askOtherPlaces)))
	mux.HandleFunc("GET /api/v1/monitors/{id}/stats", h.requireAPIKey(h.withRequestTimeout(h.getStats)))
	mux.HandleFunc("GET /api/v1/incidents", h.requireAPIKey(h.withRequestTimeout(h.listIncidents)))
	mux.HandleFunc("POST /api/v1/incidents/{id}/acknowledgement", h.requireAPIKey(h.withRequestTimeout(h.acknowledgeIncident)))
	mux.HandleFunc("DELETE /api/v1/incidents/{id}/acknowledgement", h.requireAPIKey(h.withRequestTimeout(h.acknowledgeIncident)))

	mux.HandleFunc("GET /api/v1/monitors/{id}/incidents", h.requireAPIKey(h.withRequestTimeout(h.listMonitorIncidents)))
	mux.HandleFunc("GET /api/v1/monitors/{id}/note", h.requireAPIKey(h.withRequestTimeout(h.getClientNote)))
	mux.HandleFunc("GET /api/v1/overview", h.requireAPIKey(h.withRequestTimeout(h.getOverview)))
	mux.HandleFunc("GET /api/v1/report", h.requireAPIKey(h.withRequestTimeout(h.getReport)))
	mux.HandleFunc("GET /api/v1/settings", h.requireAPIKey(h.getSettings))
	mux.HandleFunc("PUT /api/v1/settings/keep-awake", h.requireAPIKey(h.changeKeepAwake))
	mux.HandleFunc("PUT /api/v1/settings/start-with-computer", h.requireAPIKey(h.changeAutostart))
	mux.HandleFunc("PUT /api/v1/settings/heartbeat", h.requireAPIKey(h.connectHeartbeat))
	mux.HandleFunc("DELETE /api/v1/settings/heartbeat", h.requireAPIKey(h.disconnectHeartbeat))
	mux.HandleFunc("POST /api/v1/data/export", h.requireAPIKey(h.exportData))
	mux.HandleFunc("POST /api/v1/data/import", h.requireAPIKey(h.importData))
	h.registerReports(mux)
	h.registerClients(mux)
	h.registerSignals(mux)
	mux.HandleFunc("POST /api/v1/alerts/test", h.requireAPIKey(h.sendTestAlert))
	mux.HandleFunc("PUT /api/v1/alerts/telegram", h.requireAPIKey(h.connectTelegram))
	mux.HandleFunc("DELETE /api/v1/alerts/telegram", h.requireAPIKey(h.disconnectTelegram))
	mux.HandleFunc("PUT /api/v1/alerts/telegram/settings", h.requireAPIKey(h.changeBot))
	mux.HandleFunc("POST /api/v1/alerts/telegram/chats", h.requireAPIKey(h.findTelegramChats))

	mux.HandleFunc("GET /api/v1/session", h.getSession)
	mux.HandleFunc("POST /api/v1/session", h.sameOrigin(h.createSession))
	mux.HandleFunc("DELETE /api/v1/session", h.sameOrigin(h.deleteSession))
}

func (h *APIHandler) withRequestTimeout(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), h.requestTimeout)
		defer cancel()
		next(w, r.WithContext(ctx))
	}
}

func (h *APIHandler) createMonitor(w http.ResponseWriter, r *http.Request) {
	var input MonitorInput
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}

	monitor, err := h.service.Create(r.Context(), input)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, monitor)
}

func (h *APIHandler) listMonitors(w http.ResponseWriter, r *http.Request) {
	offset, limit, err := pagination(r)
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_pagination", "pagination parameters are invalid", err)
		return
	}

	items, total, err := h.service.List(r.Context(), offset, limit)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []Monitor{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
}

func (h *APIHandler) getMonitor(w http.ResponseWriter, r *http.Request) {
	monitor, err := h.service.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, monitor)
}

func (h *APIHandler) updateMonitor(w http.ResponseWriter, r *http.Request) {
	var patch MonitorPatch
	if err := decodeJSON(r, &patch); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}

	monitor, err := h.service.Update(r.Context(), r.PathValue("id"), patch)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, monitor)
}

func (h *APIHandler) deleteMonitor(w http.ResponseWriter, r *http.Request) {
	err := h.service.Delete(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *APIHandler) listChecks(w http.ResponseWriter, r *http.Request) {
	offset, limit, err := pagination(r)
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_pagination", "pagination parameters are invalid", err)
		return
	}

	items, total, err := h.service.ListChecks(r.Context(), r.PathValue("id"), offset, limit)
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	if items == nil {
		items = []CheckRecord{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":  items,
		"total":  total,
		"offset": offset,
		"limit":  limit,
	})
}

// askOtherPlaces changes nothing in the history: it only answers how the site
// looks from other countries at this moment.
func (h *APIHandler) askOtherPlaces(w http.ResponseWriter, r *http.Request) {
	monitor, err := h.service.Get(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	places, err := h.otherPlaces.Ask(r.Context(), monitor.URL, monitor.ExpectedStatus, time.Duration(monitor.TimeoutSeconds)*time.Second)
	switch {
	case errors.Is(err, errPlacesPrivate):
		h.writeRequestError(w, r, http.StatusUnprocessableEntity, "other_places_private", err.Error(), err)
	case errors.Is(err, errPlacesNeedKey):
		h.writeRequestError(w, r, http.StatusServiceUnavailable, "other_places_need_key", err.Error(), err)
	case errors.Is(err, errPlacesQuiet):
		h.writeRequestError(w, r, http.StatusServiceUnavailable, "other_places_busy", err.Error(), err)
	case err != nil:
		h.writeRequestError(w, r, http.StatusServiceUnavailable, "other_places_unavailable", "other places did not answer", err)
	default:
		writeJSON(w, http.StatusOK, map[string]any{"places": places})
	}
}

func (h *APIHandler) runManualCheck(w http.ResponseWriter, r *http.Request) {
	receipt, err := h.service.QueueManualCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, receipt)
}

func (h *APIHandler) getStats(w http.ResponseWriter, r *http.Request) {
	stats, err := h.service.Stats(r.Context(), r.PathValue("id"))
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (h *APIHandler) listIncidents(w http.ResponseWriter, r *http.Request) {
	offset, limit, err := pagination(r)
	if err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_pagination", "pagination parameters are invalid", err)
		return
	}

	status := strings.TrimSpace(r.URL.Query().Get("status"))
	items, total, err := h.service.ListIncidents(r.Context(), status, offset, limit)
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

func (h *APIHandler) requireAPIKey(next http.HandlerFunc) http.HandlerFunc {
	if h.apiKey == "" {
		// Without a key the panel is open to this computer, but not to other
		// websites in the same browser.
		return h.sameOrigin(next)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if h.validAPIKey(r) {
			next(w, r)
			return
		}
		if h.validSession(r) {
			h.sameOrigin(next)(w, r)
			return
		}
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "valid API key is required")
	}
}

func (h *APIHandler) validAPIKey(r *http.Request) bool {
	candidates := []string{
		strings.TrimSpace(r.Header.Get("X-API-Key")),
		bearerToken(r.Header.Get("Authorization")),
	}
	for _, candidate := range candidates {
		if h.matchesAPIKey(candidate) {
			return true
		}
	}
	return false
}

func (h *APIHandler) matchesAPIKey(candidate string) bool {
	if candidate == "" || len(candidate) != len(h.apiKey) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(h.apiKey)) == 1
}

func (h *APIHandler) writeRequestError(w http.ResponseWriter, r *http.Request, statusCode int, code, message string, err error) {
	h.logAPIError(r, statusCode, code, err)
	writeAPIError(w, statusCode, code, message)
}

func (h *APIHandler) writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	statusCode, code, message := mapAPIError(err)
	h.logAPIError(r, statusCode, code, err)
	writeAPIError(w, statusCode, code, message)
}

func mapAPIError(err error) (int, string, string) {
	switch {
	case errors.Is(err, ErrMonitorNotFound):
		return http.StatusNotFound, "monitor_not_found", "monitor not found"
	case errors.Is(err, ErrIncidentNotFound):
		return http.StatusNotFound, "incident_not_found", "incident not found"
	case errors.Is(err, ErrIncidentResolved):
		return http.StatusConflict, "incident_resolved", "the site is back, so the incident is closed"
	case errors.Is(err, ErrMonitorExists):
		return http.StatusConflict, "monitor_exists", "monitor already exists"
	case errors.Is(err, ErrInvalidMonitor):
		return http.StatusBadRequest, "invalid_monitor", "monitor request is invalid"
	case errors.Is(err, ErrStaleJob):
		return http.StatusConflict, "stale_check_job", "check job is no longer active"
	case errors.Is(err, ErrJobAlreadyProcessing):
		return http.StatusConflict, "check_job_processing", "check job is already processing"
	case errors.Is(err, ErrQueueFull), errors.Is(err, ErrQueueConsumerClosed):
		return http.StatusServiceUnavailable, "queue_unavailable", "check queue is unavailable"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return http.StatusServiceUnavailable, "service_unavailable", "service is temporarily unavailable"
	default:
		return http.StatusInternalServerError, "internal_error", "internal server error"
	}
}

func (h *APIHandler) logAPIError(r *http.Request, statusCode int, code string, err error) {
	if err == nil || h.logger == nil {
		return
	}
	args := []any{
		"method", r.Method,
		"path", r.URL.Path,
		"status", statusCode,
		"code", code,
		"error", err,
	}
	if statusCode >= http.StatusInternalServerError {
		h.logger.Error("API request failed", args...)
		return
	}
	h.logger.Warn("API request rejected", args...)
}

func decodeJSON(r *http.Request, target any) error {
	if r.Body == nil {
		return fmt.Errorf("request body is required")
	}
	defer r.Body.Close()

	decoder := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return fmt.Errorf("request body must contain one JSON document")
	}
	return nil
}

func pagination(r *http.Request) (int, int, error) {
	offset, err := parseNonNegativeInt(r.URL.Query().Get("offset"), 0)
	if err != nil {
		return 0, 0, err
	}
	limit, err := parseNonNegativeInt(r.URL.Query().Get("limit"), defaultPageLimit)
	if err != nil {
		return 0, 0, err
	}
	if limit == 0 || limit > maxPageLimit {
		return 0, 0, fmt.Errorf("limit must be between 1 and %d", maxPageLimit)
	}
	return offset, limit, nil
}

func parseNonNegativeInt(raw string, defaultValue int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return defaultValue, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, fmt.Errorf("value must be a non-negative integer")
	}
	return value, nil
}

func bearerToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	scheme, token, ok := strings.Cut(raw, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	return strings.TrimSpace(token)
}

func writeAPIError(w http.ResponseWriter, statusCode int, code, message string) {
	writeJSON(w, statusCode, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
