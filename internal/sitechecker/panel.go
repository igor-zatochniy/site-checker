package sitechecker

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"
)

//go:embed panel
var panelFiles embed.FS

// The panel loads nothing from other hosts and runs no inline code, so the
// policy can forbid both.
const panelContentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; " +
	"font-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; " +
	"base-uri 'none'; frame-ancestors 'none'"

var panelContentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml",
	".txt":   "text/plain; charset=utf-8",
	".woff2": "font/woff2",
}

// PanelSettings holds non-secret configuration that the panel shows to a
// signed-in person.
type PanelSettings struct {
	// Desktop means that the program runs on the reader's own computer.
	Desktop bool          `json:"desktop"`
	Version string        `json:"version"`
	Alerts  PanelAlerts   `json:"alerts"`
	Contact *PanelContact `json:"contact,omitempty"`
	// KeepAwake is set if the program can keep this computer from sleeping.
	KeepAwake *bool `json:"keep_awake,omitempty"`
	// StartsWithComputer is set if the program can start by itself.
	StartsWithComputer *bool `json:"starts_with_computer,omitempty"`
	// Copies is set if the panel can save and load copies of the data.
	Copies *PanelCopies `json:"copies,omitempty"`
	// Heartbeat is set if another service can watch this server.
	Heartbeat *HeartbeatStatus `json:"heartbeat,omitempty"`
	// Reports is set if the program makes monthly reports by itself.
	Reports *PanelReports `json:"reports,omitempty"`
	// Bot is set if Telegram is connected.
	Bot *BotStatus `json:"bot,omitempty"`
	// OtherPlaces tells that the program can ask other countries about a site.
	OtherPlaces bool `json:"other_places,omitempty"`
	// Signals tells that programs without an address can report by themselves.
	Signals bool `json:"signals,omitempty"`
}

// PanelReports is what a report that a person makes in the panel shares with
// the monthly ones.
type PanelReports struct {
	Send bool   `json:"send"`
	Name string `json:"name,omitempty"`
	// Logo is the address of the logo. It changes together with the picture.
	Logo string `json:"logo,omitempty"`
}

type PanelCopies struct {
	// Daily is set if the program makes a copy every day by itself.
	Daily *DailyCopiesStatus `json:"daily,omitempty"`
}

type PanelAlerts struct {
	Enabled          bool     `json:"enabled"`
	Channels         []string `json:"channels"`
	Editable         bool     `json:"editable"`
	FailureThreshold int      `json:"failure_threshold"`
	CooldownSeconds  int      `json:"cooldown_seconds"`
}

type PanelContact struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

func NewPanelSettings(cfg Config, version string) PanelSettings {
	channels := cfg.AlertChannels()
	settings := PanelSettings{
		Version: version,
		Desktop: cfg.Desktop,
		Alerts: PanelAlerts{
			Enabled:          len(channels) > 0,
			Channels:         append([]string{}, channels...),
			Editable:         cfg.StorageType == storageTypeFile,
			FailureThreshold: cfg.AlertFailureThreshold,
			CooldownSeconds:  int(cfg.AlertCooldown / time.Second),
		},
	}
	if cfg.PanelContactURL != "" {
		settings.Contact = &PanelContact{Name: cfg.PanelContactName, URL: cfg.PanelContactURL}
	}
	return settings
}

func (h *APIHandler) getSettings(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	settings := PanelSettings{}
	if current := h.panel.Load(); current != nil {
		settings = *current
	}
	if h.keepAwake != nil {
		enabled := h.keepAwake.Enabled()
		settings.KeepAwake = &enabled
	}
	if h.autostart != nil {
		enabled := h.autostart.Enabled()
		settings.StartsWithComputer = &enabled
	}
	if h.keeper != nil {
		settings.Copies = &PanelCopies{}
		if h.dailyCopies != nil {
			status := h.dailyCopies.Status()
			settings.Copies.Daily = &status
		}
	}
	if h.reports != nil {
		reports := h.reports.Panel()
		settings.Reports = &reports
	}
	settings.OtherPlaces = h.otherPlaces != nil
	_, settings.Signals = h.signals()
	if h.telegramSender() != nil {
		status := h.botSettings.Status()
		settings.Bot = &status
	}
	if h.heartbeat != nil {
		status := h.heartbeat.Status()
		settings.Heartbeat = &status
	}
	writeJSON(w, http.StatusOK, settings)
}

type panelAsset struct {
	content     []byte
	contentType string
	etag        string
}

// RegisterPanel serves the browser panel. Its files hold no data and need no
// session: the panel reads everything through the authenticated API.
func RegisterPanel(mux *http.ServeMux) {
	assets := loadPanelAssets()
	page := servePanelAsset(assets["index.html"], "no-cache")
	for _, route := range []string{"/{$}", "/sites/{id}", "/clients", "/incidents", "/report", "/reports"} {
		mux.HandleFunc("GET "+route, page)
	}
	for name, asset := range assets {
		if name == "index.html" {
			continue
		}
		cacheControl := "no-cache"
		if path.Ext(name) == ".woff2" {
			cacheControl = "public, max-age=31536000, immutable"
		}
		mux.HandleFunc("GET /assets/"+name, servePanelAsset(asset, cacheControl))
	}
}

func loadPanelAssets() map[string]panelAsset {
	assets := make(map[string]panelAsset)
	err := fs.WalkDir(panelFiles, "panel", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		content, err := panelFiles.ReadFile(name)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(content)
		assets[strings.TrimPrefix(name, "panel/")] = panelAsset{
			content:     content,
			contentType: panelContentTypes[path.Ext(name)],
			etag:        `"` + hex.EncodeToString(digest[:16]) + `"`,
		}
		return nil
	})
	if err != nil {
		// Embedded files cannot fail to load in a binary that compiled.
		panic(err)
	}
	return assets
}

func servePanelAsset(asset panelAsset, cacheControl string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := w.Header()
		header.Set("Content-Type", asset.contentType)
		header.Set("Cache-Control", cacheControl)
		header.Set("ETag", asset.etag)
		header.Set("Content-Security-Policy", panelContentSecurityPolicy)
		header.Set("X-Content-Type-Options", "nosniff")
		header.Set("Referrer-Policy", "no-referrer")
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(asset.content))
	}
}
