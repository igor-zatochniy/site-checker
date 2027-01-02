package sitechecker

import (
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestPanelPagesAreServedWithoutSession(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)
	for _, route := range []string{"/", "/sites/mon_1", "/clients", "/incidents", "/report", "/reports"} {
		resp := panelRequest(t, server, http.MethodGet, route, "", nil)
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `<div id="app">`) {
			t.Fatalf("GET %s: status = %d", route, resp.StatusCode)
		}
		policy := resp.Header.Get("Content-Security-Policy")
		if !strings.Contains(policy, "script-src 'self'") || strings.Contains(policy, "unsafe") {
			t.Fatalf("GET %s: weak content security policy %q", route, policy)
		}
	}
	if resp := panelRequest(t, server, http.MethodGet, "/unknown", "", nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown page status = %d, want 404", resp.StatusCode)
	}
}

func TestPanelAssetsHaveTypeAndRevalidate(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)
	resp := panelRequest(t, server, http.MethodGet, "/assets/app.js", "", nil)
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("app.js: status = %d, type = %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	again := panelRequest(t, server, http.MethodGet, "/assets/app.js", "", func(r *http.Request) {
		r.Header.Set("If-None-Match", resp.Header.Get("ETag"))
	})
	if again.StatusCode != http.StatusNotModified {
		t.Fatalf("revalidation status = %d, want 304", again.StatusCode)
	}
	for name, asset := range loadPanelAssets() {
		if asset.contentType == "" {
			t.Errorf("%s has no content type", name)
		}
	}
}

// The content security policy blocks other hosts and inline code. A violation
// would show up only in a browser, so catch the usual forms here.
func TestPanelFilesAreSelfContained(t *testing.T) {
	reference := regexp.MustCompile(`(?:src|href)="([^"]+)"|url\(([^)]+)\)|from '([^']+)'`)
	inline := regexp.MustCompile(`(?i)<script(?:\s[^>]*)?>[^<]|<style|\sstyle="|\son[a-z]+="|\binnerHTML\b`)
	assets := loadPanelAssets()
	err := fs.WalkDir(panelFiles, "panel", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || path.Ext(name) == ".woff2" || path.Ext(name) == ".txt" {
			return err
		}
		content, err := panelFiles.ReadFile(name)
		if err != nil {
			return err
		}
		if match := inline.Find(content); match != nil {
			t.Errorf("%s contains inline code or raw HTML: %q", name, match)
		}
		for _, match := range reference.FindAllStringSubmatch(string(content), -1) {
			target := strings.TrimPrefix(strings.TrimPrefix(match[1]+match[2]+match[3], "/assets/"), "./")
			if _, exists := assets[target]; !exists {
				t.Errorf("%s refers to %q, which is not part of the panel", name, target)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPanelSettingsHoldNoSecrets(t *testing.T) {
	server, handler := newPanelTestServer(t, testPanelAPIKey)
	handler.SetPanelSettings(NewPanelSettings(Config{
		APIKey:                testPanelAPIKey,
		AlertWebhookURL:       "https://hooks.example.com/secret-token",
		AlertFailureThreshold: 3,
		AlertCooldown:         10 * time.Minute,
		PanelContactName:      "Igor",
		PanelContactURL:       "https://example.com/contact",
	}, "v1.2.3"))

	if resp := panelRequest(t, server, http.MethodGet, "/api/v1/settings", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("settings without a key: status = %d, want 401", resp.StatusCode)
	}
	resp := panelRequest(t, server, http.MethodGet, "/api/v1/settings", "", func(r *http.Request) { r.Header.Set("X-API-Key", testPanelAPIKey) })
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), "secret-token") || strings.Contains(string(body), testPanelAPIKey) {
		t.Fatalf("settings expose a secret: %s", body)
	}
	var settings PanelSettings
	if err := json.Unmarshal(body, &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.Alerts.Enabled || settings.Alerts.CooldownSeconds != 600 || settings.Contact == nil || settings.Contact.Name != "Igor" {
		t.Fatalf("settings = %+v", settings)
	}
}

func TestValidateContactURL(t *testing.T) {
	for raw, valid := range map[string]bool{
		"": true, "https://t.me/example": true, "mailto:me@example.com": true,
		"javascript:alert(1)": false, "http://example.com": false, "https://": false, "mailto:": false, "example.com": false,
	} {
		if err := validateContactURL(raw); (err == nil) != valid {
			t.Errorf("validateContactURL(%q) error = %v, want valid = %t", raw, err, valid)
		}
	}
}

func TestPanelConfiguration(t *testing.T) {
	t.Setenv("APP_ENV", "local")
	t.Setenv("AUTH_DISABLED", "true")
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.PanelEnabled || NewPanelSettings(cfg, "dev").Contact != nil {
		t.Fatalf("defaults: enabled = %t, contact URL = %q", cfg.PanelEnabled, cfg.PanelContactURL)
	}
	t.Setenv("PANEL_CONTACT_URL", "javascript:alert(1)")
	if _, err := LoadConfig(); err == nil || !strings.Contains(err.Error(), "PANEL_CONTACT_URL") {
		t.Fatalf("unsafe contact URL: error = %v", err)
	}
}

// Whoever takes an outage in the panel can say who they are, so that the
// others know whom to ask.
func TestPanelNamesThePersonInCharge(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	repo := handler.service.repo.(*InMemoryMonitorRepository)
	monitor, err := repo.Create(t.Context(), MonitorInput{URL: "https://shop.example/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	addTestCheck(t, t.Context(), repo, monitor, false, 20, AlertPolicy{Enabled: true, FailureThreshold: 1})
	open, _, err := repo.ListIncidents(t.Context(), incidentStatusOpen, 0, 1)
	if err != nil || len(open) != 1 {
		t.Fatalf("open = %+v, %v", open, err)
	}
	route := "/api/v1/incidents/" + open[0].ID + "/acknowledgement"
	for _, test := range []struct {
		body   string
		status int
		person string
	}{
		{`{"acknowledged_by":"` + strings.Repeat("я", 61) + `"}`, http.StatusBadRequest, ""},
		{`{"acknowledged_by":"two\nlines"}`, http.StatusBadRequest, ""},
		{`{"somebody":"Olena"}`, http.StatusBadRequest, ""},
		{``, http.StatusOK, ""},
		{`{"acknowledged_by":"  Olena "}`, http.StatusOK, "Olena"},
		{`{"acknowledged_by":"Igor"}`, http.StatusOK, "Olena"},
	} {
		resp := panelRequest(t, server, http.MethodPost, route, test.body, nil)
		if resp.StatusCode != test.status {
			t.Errorf("%s: status = %d, want %d", test.body, resp.StatusCode, test.status)
			continue
		}
		if test.status != http.StatusOK {
			continue
		}
		var incident Incident
		decodeResponse(t, resp, &incident)
		if incident.AcknowledgedBy != test.person || incident.AcknowledgedAt.IsZero() {
			t.Errorf("%s: incident = %+v", test.body, incident)
		}
	}
}
