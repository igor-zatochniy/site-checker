package sitechecker

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const testPanelAPIKey = "panel-test-key-with-32-characters"

func newPanelTestServer(t *testing.T, apiKey string) (*httptest.Server, *APIHandler) {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	service := NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger)
	handler := NewAPIHandler(service, apiKey, logger)
	handler.wrongKeyPause = time.Millisecond
	mux := http.NewServeMux()
	handler.Register(mux)
	RegisterPanel(mux)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server, handler
}

func panelRequest(t *testing.T, server *httptest.Server, method, path, body string, edit func(*http.Request)) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, server.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if edit != nil {
		edit(req)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func signIn(t *testing.T, server *httptest.Server, body string, edit func(*http.Request)) *http.Cookie {
	t.Helper()
	resp := panelRequest(t, server, http.MethodPost, "/api/v1/session", body, edit)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sign in status = %d", resp.StatusCode)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 {
		t.Fatalf("sign in set %d cookies, want 1", len(cookies))
	}
	return cookies[0]
}

func TestSessionGivesAccessToAPI(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)

	if resp := panelRequest(t, server, http.MethodGet, "/api/v1/overview", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status without a session = %d, want 401", resp.StatusCode)
	}
	cookie := signIn(t, server, `{"api_key":" `+testPanelAPIKey+` "}`, nil)
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode || cookie.Path != "/" {
		t.Fatalf("session cookie is not protected: %+v", cookie)
	}
	if !cookie.Expires.IsZero() {
		t.Fatal("a session that is not remembered must end with the browser")
	}
	withCookie := func(r *http.Request) { r.AddCookie(cookie) }
	if resp := panelRequest(t, server, http.MethodGet, "/api/v1/overview", "", withCookie); resp.StatusCode != http.StatusOK {
		t.Fatalf("status with a session = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(cookie.Value, testPanelAPIKey) {
		t.Fatal("session cookie contains the API key")
	}

	resp := panelRequest(t, server, http.MethodDelete, "/api/v1/session", "", withCookie)
	if resp.StatusCode != http.StatusNoContent || len(resp.Cookies()) != 1 || resp.Cookies()[0].MaxAge >= 0 {
		t.Fatalf("sign out did not clear the cookie: status=%d cookies=%v", resp.StatusCode, resp.Cookies())
	}
}

func TestSessionRejectsWrongKey(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)
	for _, body := range []string{`{"api_key":""}`, `{"api_key":"wrong"}`, `{}`} {
		resp := panelRequest(t, server, http.MethodPost, "/api/v1/session", body, nil)
		if resp.StatusCode != http.StatusUnauthorized || len(resp.Cookies()) != 0 {
			t.Fatalf("body %s: status = %d, cookies = %v", body, resp.StatusCode, resp.Cookies())
		}
	}
}

func TestGuessingKeysIsSlow(t *testing.T) {
	server, handler := newPanelTestServer(t, testPanelAPIKey)
	handler.wrongKeyPause = 50 * time.Millisecond
	started := time.Now()
	resp := panelRequest(t, server, http.MethodPost, "/api/v1/session", `{"api_key":"wrong"}`, nil)
	if took := time.Since(started); resp.StatusCode != http.StatusUnauthorized || took < handler.wrongKeyPause {
		t.Fatalf("status = %d after %s", resp.StatusCode, took)
	}

	for range wrongKeysAtOnce {
		handler.wrongKeys <- struct{}{}
	}
	resp = panelRequest(t, server, http.MethodPost, "/api/v1/session", `{"api_key":"wrong"}`, nil)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status with many wrong keys = %d", resp.StatusCode)
	}
	// Somebody who guesses does not lock out the owner.
	signIn(t, server, `{"api_key":"`+testPanelAPIKey+`"}`, nil)
}

func TestRememberedSessionOverHTTPSUsesHostCookie(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)
	overHTTPS := func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https") }
	cookie := signIn(t, server, `{"api_key":"`+testPanelAPIKey+`","remember":true}`, overHTTPS)
	if cookie.Name != secureSessionCookieName || !cookie.Secure {
		t.Fatalf("cookie over HTTPS = %+v", cookie)
	}
	if left := time.Until(cookie.Expires); left < rememberedSessionTTL-time.Hour || left > rememberedSessionTTL+time.Hour {
		t.Fatalf("remembered session lasts %s, want about %s", left, rememberedSessionTTL)
	}
}

func TestSessionBlocksRequestsFromOtherWebsites(t *testing.T) {
	server, _ := newPanelTestServer(t, testPanelAPIKey)
	cookie := signIn(t, server, `{"api_key":"`+testPanelAPIKey+`"}`, nil)
	const monitor = `{"url":"https://example.com","interval_seconds":60,"timeout_seconds":5,"expected_status":200}`
	from := func(site string, credentials func(*http.Request)) func(*http.Request) {
		return func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Site", site)
			credentials(r)
		}
	}
	withCookie := func(r *http.Request) { r.AddCookie(cookie) }
	withKey := func(r *http.Request) { r.Header.Set("X-API-Key", testPanelAPIKey) }

	if resp := panelRequest(t, server, http.MethodPost, "/api/v1/monitors", monitor, from("cross-site", withCookie)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site request with a session: status = %d, want 403", resp.StatusCode)
	}
	if resp := panelRequest(t, server, http.MethodPost, "/api/v1/session", `{"api_key":"`+testPanelAPIKey+`"}`, from("cross-site", func(*http.Request) {})); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-site sign in: status = %d, want 403", resp.StatusCode)
	}
	if resp := panelRequest(t, server, http.MethodPost, "/api/v1/monitors", monitor, from("same-origin", withCookie)); resp.StatusCode != http.StatusCreated {
		t.Fatalf("panel request: status = %d, want 201", resp.StatusCode)
	}
	if resp := panelRequest(t, server, http.MethodGet, "/api/v1/monitors", "", from("cross-site", withKey)); resp.StatusCode != http.StatusOK {
		t.Fatalf("API key request: status = %d, want 200", resp.StatusCode)
	}
}

func TestSessionSignerRejectsInvalidTokens(t *testing.T) {
	now := time.Date(2026, time.December, 25, 9, 0, 0, 0, time.UTC)
	signer := newSessionSigner(testPanelAPIKey)
	signer.now = func() time.Time { return now }
	token, _ := signer.issue(time.Hour)
	if !signer.valid(token) {
		t.Fatal("fresh token is rejected")
	}

	otherKey := newSessionSigner(testPanelAPIKey + "-rotated")
	otherKey.now = signer.now
	if otherKey.valid(token) {
		t.Fatal("token survives a changed API key")
	}
	parts := strings.Split(token, ".")
	parts[1] = "99999999999"
	for name, invalid := range map[string]string{
		"empty": "", "no signature": "v1.99999999999.x", "extended": strings.Join(parts, "."), "cut": token[:len(token)-1],
	} {
		if signer.valid(invalid) {
			t.Errorf("%s token is accepted", name)
		}
	}
	now = now.Add(time.Hour)
	if signer.valid(token) {
		t.Fatal("expired token is accepted")
	}
}

func TestSessionStateWithoutAuthentication(t *testing.T) {
	server, _ := newPanelTestServer(t, "")
	var state sessionState
	decodeResponse(t, panelRequest(t, server, http.MethodGet, "/api/v1/session", "", nil), &state)
	if !state.Authenticated || state.AuthRequired {
		t.Fatalf("session state = %+v", state)
	}
}
