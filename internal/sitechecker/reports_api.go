package sitechecker

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// A logo over a slow connection and a file on its way to Telegram take longer
// than the usual questions.
const reportTransferTime = time.Minute

// SetReports lets the panel show, change, and send the monthly reports.
func (h *APIHandler) SetReports(reports *Reports) {
	h.reports = reports
}

func (h *APIHandler) reportsSupported(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.reports == nil {
			writeAPIError(w, http.StatusConflict, "reports_unsupported", "monthly reports work with STORAGE_TYPE=file")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		next(w, r)
	}
}

func (h *APIHandler) registerReports(mux *http.ServeMux) {
	for route, handler := range map[string]http.HandlerFunc{
		"GET /api/v1/reports":                    h.listReports,
		"PUT /api/v1/reports/settings":           h.changeReports,
		"GET /api/v1/reports/logo":               h.getReportLogo,
		"PUT /api/v1/reports/logo":               h.putReportLogo,
		"DELETE /api/v1/reports/logo":            h.deleteReportLogo,
		"GET /api/v1/reports/{month}/{id}":       h.getMonthlyReport,
		"POST /api/v1/reports/{month}/{id}/send": h.sendMonthlyReport,
		"GET /api/v1/reports/{month}/{id}/work":  h.getReportWork,
		"PUT /api/v1/reports/{month}/{id}/work":  h.putReportWork,
	} {
		mux.HandleFunc(route, h.requireAPIKey(h.reportsSupported(handler)))
	}
}

func (h *APIHandler) listReports(w http.ResponseWriter, r *http.Request) {
	status, err := h.reports.Status(time.Now())
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, status)
}

func (h *APIHandler) changeReports(w http.ResponseWriter, r *http.Request) {
	var choice ReportsChoice
	if err := decodeJSON(r, &choice); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	var undrawable *errUndrawable
	switch err := h.reports.Choose(choice); {
	case errors.Is(err, errInvalidLanguage):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_language", err.Error())
	case errors.Is(err, errReportNameLength), errors.As(err, &undrawable):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_name", err.Error())
	case err != nil:
		h.reportsNotSaved(w, err)
	default:
		h.listReports(w, r)
	}
}

func (h *APIHandler) reportsNotSaved(w http.ResponseWriter, err error) {
	h.logger.Error("Failed to save the settings of the reports", "error", err)
	writeAPIError(w, http.StatusInternalServerError, "settings_not_saved", errSettingsNotSaved.Error())
}

func (h *APIHandler) getReportLogo(w http.ResponseWriter, _ *http.Request) {
	logo := h.reports.Logo()
	if len(logo) == 0 {
		writeAPIError(w, http.StatusNotFound, "no_logo", "the reports have no logo")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(logo) // #nosec G705 -- the program drew this PNG itself.
}

func (h *APIHandler) putReportLogo(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(reportTransferTime))
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(reportTransferTime))
	content, err := io.ReadAll(http.MaxBytesReader(w, r.Body, largestLogoFile))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		writeAPIError(w, http.StatusRequestEntityTooLarge, "logo_too_large", errLogoTooLarge.Error())
		return
	case err != nil:
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_request", "the file did not arrive", err)
		return
	case len(content) == 0:
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_logo", errNotALogo.Error())
		return
	}
	switch err := h.reports.SetLogo(content); {
	case errors.Is(err, errLogoTooLarge):
		writeAPIError(w, http.StatusRequestEntityTooLarge, "logo_too_large", err.Error())
	case errors.Is(err, errInvisibleLogo):
		writeAPIError(w, http.StatusUnprocessableEntity, "invisible_logo", err.Error())
	case errors.Is(err, errNotALogo):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_logo", err.Error())
	case err != nil:
		h.reportsNotSaved(w, err)
	default:
		h.listReports(w, r)
	}
}

func (h *APIHandler) deleteReportLogo(w http.ResponseWriter, r *http.Request) {
	if err := h.reports.SetLogo(nil); err != nil {
		h.reportsNotSaved(w, err)
		return
	}
	h.listReports(w, r)
}

func (h *APIHandler) getMonthlyReport(w http.ResponseWriter, r *http.Request) {
	language := r.URL.Query().Get("language")
	if language != "" && languageOf(language) == nil {
		writeAPIError(w, http.StatusBadRequest, "invalid_language", errInvalidLanguage.Error())
		return
	}
	report, err := h.reports.Report(r.PathValue("month"), r.PathValue("id"), language, time.Now())
	if errors.Is(err, errNoReport) {
		writeAPIError(w, http.StatusNotFound, "no_report", err.Error())
		return
	}
	if err != nil {
		h.writeStoreError(w, r, err)
		return
	}
	header := w.Header()
	header.Set("Content-Type", "application/pdf")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Disposition", `inline; filename="`+plainFileName(report.Name)+`"; filename*=UTF-8''`+encodedFileName(report.Name))
	_, _ = w.Write(report.Content) // #nosec G705 -- a PDF that the program drew, and never a page.
}

// plainFileName is for programs that know only the English alphabet.
func plainFileName(name string) string {
	return strings.Map(func(letter rune) rune {
		if letter < ' ' || letter > '~' || letter == '"' || letter == '\\' {
			return '-'
		}
		return letter
	}, name)
}

func encodedFileName(name string) string {
	const hex = "0123456789ABCDEF"
	var encoded strings.Builder
	for _, letter := range []byte(name) {
		if letter == '.' || letter == '-' || letter >= '0' && letter <= '9' || letter|0x20 >= 'a' && letter|0x20 <= 'z' {
			encoded.WriteByte(letter)
			continue
		}
		encoded.Write([]byte{'%', hex[letter>>4], hex[letter&15]})
	}
	return encoded.String()
}

func (h *APIHandler) sendMonthlyReport(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(reportTransferTime))
	switch err := h.reports.Send(r.Context(), r.PathValue("month"), r.PathValue("id")); {
	case errors.Is(err, errNoReport):
		writeAPIError(w, http.StatusNotFound, "no_report", err.Error())
	case errors.Is(err, errNoTelegram):
		writeAPIError(w, http.StatusConflict, "telegram_not_connected", err.Error())
	case err != nil:
		h.logger.Warn("The report did not arrive in Telegram", "error", err)
		writeAPIError(w, http.StatusBadGateway, "report_not_sent", err.Error())
	default:
		h.listReports(w, r)
	}
}

func (h *APIHandler) getReportWork(w http.ResponseWriter, r *http.Request) {
	work, err := h.reports.Work(r.PathValue("month"), r.PathValue("id"), time.Now())
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "no_report", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, work)
}

func (h *APIHandler) putReportWork(w http.ResponseWriter, r *http.Request) {
	var note WorkNote
	if err := decodeJSON(r, &note); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	var undrawable *errUndrawable
	switch err := h.reports.SetWork(r.PathValue("month"), r.PathValue("id"), note, time.Now()); {
	case errors.Is(err, errNoReport):
		writeAPIError(w, http.StatusNotFound, "no_report", err.Error())
	case errors.Is(err, errWorkTooLong), errors.Is(err, errWorkScore), errors.As(err, &undrawable):
		writeAPIError(w, http.StatusUnprocessableEntity, "invalid_work", err.Error())
	case err != nil:
		h.logger.Error("Failed to save what was done", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "work_not_saved", errWorkNotSaved.Error())
	default:
		h.listReports(w, r)
	}
}
