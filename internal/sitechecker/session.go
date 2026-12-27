package sitechecker

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	sessionCookieName       = "site_checker_session"
	secureSessionCookieName = "__Host-site_checker_session"
	sessionTokenVersion     = "v1"
	browserSessionTTL       = 12 * time.Hour
	rememberedSessionTTL    = 30 * 24 * time.Hour
	wrongKeyPause           = time.Second
	wrongKeysAtOnce         = 10
)

// sessionSigner issues stateless sessions for the browser panel. The signing
// key is derived from the API key, so every API replica accepts the same
// session without shared state, and rotating API_KEY ends all sessions.
type sessionSigner struct {
	key []byte
	now func() time.Time
}

func newSessionSigner(apiKey string) *sessionSigner {
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte("site-checker panel session key v1"))
	return &sessionSigner{key: mac.Sum(nil), now: time.Now}
}

func (s *sessionSigner) issue(ttl time.Duration) (string, time.Time) {
	expiresAt := s.now().Add(ttl).UTC().Truncate(time.Second)
	payload := strings.Join([]string{
		sessionTokenVersion,
		strconv.FormatInt(expiresAt.Unix(), 10),
		rand.Text(),
	}, ".")
	return payload + "." + s.sign(payload), expiresAt
}

func (s *sessionSigner) valid(token string) bool {
	separator := strings.LastIndexByte(token, '.')
	if separator < 0 {
		return false
	}
	payload, signature := token[:separator], token[separator+1:]
	if subtle.ConstantTimeCompare([]byte(signature), []byte(s.sign(payload))) != 1 {
		return false
	}
	parts := strings.Split(payload, ".")
	if len(parts) != 3 || parts[0] != sessionTokenVersion {
		return false
	}
	expiresAt, err := strconv.ParseInt(parts[1], 10, 64)
	return err == nil && s.now().Unix() < expiresAt
}

func (s *sessionSigner) sign(payload string) string {
	mac := hmac.New(sha256.New, s.key)
	mac.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

type sessionInput struct {
	APIKey   string `json:"api_key"`
	Remember bool   `json:"remember"`
}

type sessionState struct {
	Authenticated bool `json:"authenticated"`
	AuthRequired  bool `json:"auth_required"`
}

func (h *APIHandler) getSession(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, sessionState{
		Authenticated: h.apiKey == "" || h.validAPIKey(r) || h.validSession(r),
		AuthRequired:  h.apiKey != "",
	})
}

func (h *APIHandler) createSession(w http.ResponseWriter, r *http.Request) {
	var input sessionInput
	if err := decodeJSON(r, &input); err != nil {
		h.writeRequestError(w, r, http.StatusBadRequest, "invalid_json", "request body must be valid JSON", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if h.apiKey == "" {
		writeJSON(w, http.StatusOK, sessionState{Authenticated: true})
		return
	}
	if !h.matchesAPIKey(strings.TrimSpace(input.APIKey)) {
		if !h.pauseAfterWrongKey(r.Context()) {
			writeAPIError(w, http.StatusTooManyRequests, "too_many_attempts", "too many wrong passwords at the moment, try again in a few seconds")
			return
		}
		writeAPIError(w, http.StatusUnauthorized, "unauthorized", "valid API key is required")
		return
	}

	ttl := browserSessionTTL
	if input.Remember {
		ttl = rememberedSessionTTL
	}
	token, expiresAt := h.sessions.issue(ttl)
	cookie := sessionCookie(r, token)
	// Without Expires the browser drops the cookie when it closes. The signed
	// token still expires on its own, whatever the browser does.
	if input.Remember {
		cookie.Expires = expiresAt
	}
	http.SetCookie(w, cookie)
	writeJSON(w, http.StatusOK, sessionState{Authenticated: true, AuthRequired: true})
}

// pauseAfterWrongKey makes guessing slow without locking anybody out: a right
// password always works at once. False means that too many wrong ones wait.
func (h *APIHandler) pauseAfterWrongKey(ctx context.Context) bool {
	select {
	case h.wrongKeys <- struct{}{}:
		defer func() { <-h.wrongKeys }()
	default:
		return false
	}
	select {
	case <-ctx.Done():
	case <-time.After(h.wrongKeyPause):
	}
	return true
}

func (h *APIHandler) deleteSession(w http.ResponseWriter, r *http.Request) {
	cookie := sessionCookie(r, "")
	cookie.MaxAge = -1
	http.SetCookie(w, cookie)
	w.WriteHeader(http.StatusNoContent)
}

// sameOrigin rejects state-changing requests that another website started in a
// signed-in browser. Clients that send an API key header are not affected.
func (h *APIHandler) sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h.crossOrigin.Check(r); err != nil {
			h.writeRequestError(w, r, http.StatusForbidden, "cross_origin_request", "request must come from the Site Checker panel", err)
			return
		}
		next(w, r)
	}
}

func (h *APIHandler) validSession(r *http.Request) bool {
	if h.sessions == nil {
		return false
	}
	cookie, err := r.Cookie(sessionCookieNameFor(r))
	return err == nil && h.sessions.valid(cookie.Value)
}

func sessionCookie(r *http.Request, value string) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieNameFor(r),
		Value:    value,
		Path:     "/",
		Secure:   servedOverHTTPS(r),
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
	}
}

// sessionCookieNameFor uses the __Host- prefix whenever the browser can accept
// it. Browsers reject that prefix on plain HTTP, which local setups use.
func sessionCookieNameFor(r *http.Request) string {
	if servedOverHTTPS(r) {
		return secureSessionCookieName
	}
	return sessionCookieName
}

// servedOverHTTPS trusts X-Forwarded-Proto because it only makes the caller's
// own cookie stricter; it never grants access.
func servedOverHTTPS(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}
