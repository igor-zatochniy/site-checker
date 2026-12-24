package sitechecker

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func testCheckerConfig(t testing.TB) Config {
	t.Helper()
	policy, err := ParseStatusPolicy("200-299")
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		HTTPTimeout:    time.Second,
		MaxBodyBytes:   5,
		MaxHeaderBytes: 1024,
		ExpectedStatus: policy,
		UserAgent:      "site-checker-test",
	}
}

func TestCheckerLimitsBodyAndMarksHealthyStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("User-Agent"); got != "site-checker-test" {
			t.Fatalf("User-Agent = %q", got)
		}
		_, _ = w.Write([]byte("0123456789"))
	}))
	defer server.Close()

	checker := NewChecker(server.Client(), testCheckerConfig(t), nil)
	result := checker.Check(t.Context(), CheckJob{URL: server.URL})

	if !result.Healthy {
		t.Fatalf("result.Healthy = false, error = %q", result.Error)
	}
	if result.BytesRead != 5 {
		t.Fatalf("BytesRead = %d, want 5", result.BytesRead)
	}
	if result.Duration <= 0 {
		t.Fatalf("Duration = %s, want positive", result.Duration)
	}
}

func TestCheckerMarksUnexpectedStatusUnhealthy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	checker := NewChecker(server.Client(), testCheckerConfig(t), nil)
	result := checker.Check(t.Context(), CheckJob{URL: server.URL})

	if result.Healthy {
		t.Fatal("result.Healthy = true, want false")
	}
	if result.StatusCode != http.StatusInternalServerError {
		t.Fatalf("StatusCode = %d, want 500", result.StatusCode)
	}
}

func TestCheckerExpectedStatusUsesFinalRedirectResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/old" {
			http.Redirect(w, r, "/new", http.StatusMovedPermanently)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := testCheckerConfig(t)
	policy, err := ParseStatusPolicy("301")
	if err != nil {
		t.Fatal(err)
	}
	cfg.ExpectedStatus = policy

	checker := NewChecker(server.Client(), cfg, nil)
	result := checker.Check(t.Context(), CheckJob{URL: server.URL + "/old"})

	if result.Healthy {
		t.Fatal("result.Healthy = true, want false for final status 200")
	}
	if result.StatusCode != http.StatusOK {
		t.Fatalf("StatusCode = %d, want final status 200", result.StatusCode)
	}
}

func TestCheckerTransportErrorDoesNotPersistURLSecrets(t *testing.T) {
	const (
		secretPath  = "SECRET_PATH"
		secretQuery = "SECRET_QUERY"
	)
	client := &http.Client{Transport: checkerRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("dial tcp: connection refused")
	})}
	checker := NewChecker(client, testCheckerConfig(t), nil)

	result := checker.Check(t.Context(), CheckJob{
		URL: "https://example.com/" + secretPath + "?token=" + secretQuery,
	})

	if !strings.Contains(result.Error, "connection refused") {
		t.Fatalf("sanitized transport error lost its cause: %q", result.Error)
	}
	if strings.Contains(result.Error, secretPath) || strings.Contains(result.Error, secretQuery) {
		t.Fatalf("transport error leaked URL secret: %q", result.Error)
	}
}

func TestStoredErrorTextIsAcceptedByPostgreSQL(t *testing.T) {
	// "\xef\xf0\xe8" is Cyrillic text in windows-1251. Go 1.27 puts such redirect hosts
	// into lookup errors as raw bytes, while Go 1.26 converts them to ASCII first.
	const remoteText = "lookup \xef\xf0\xe8.example\x00: no such host"
	client := &http.Client{Transport: checkerRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New(remoteText)
	})}
	result := NewChecker(client, testCheckerConfig(t), nil).Check(t.Context(), CheckJob{URL: "https://example.com"})

	record := CheckRecordFromResult(result)
	if !utf8.ValidString(record.Error) || strings.Contains(record.Error, "\x00") {
		t.Fatalf("record error = %q, want valid UTF-8 without NUL bytes", record.Error)
	}
	if !strings.HasPrefix(record.Error, "lookup ") || !strings.HasSuffix(record.Error, ".example: no such host") {
		t.Fatalf("record error lost its readable text: %q", record.Error)
	}

	const readable = "lookup приклад.example: no such host"
	if got := CheckRecordFromResult(CheckResult{Error: readable}).Error; got != readable {
		t.Fatalf("valid error text changed to %q", got)
	}
}

func TestStoredAlertErrorKeepsLimitAndValidUTF8(t *testing.T) {
	got := truncateAlertError("x" + strings.Repeat("я", 4096))
	if len(got) > 4096 || len(got) < 4090 || !utf8.ValidString(got) {
		t.Fatalf("truncated alert error has %d bytes, valid UTF-8 = %t", len(got), utf8.ValidString(got))
	}
	if got := truncateAlertError("bad \xff byte\x00"); !utf8.ValidString(got) || strings.Contains(got, "\x00") {
		t.Fatalf("short alert error = %q, want valid UTF-8 without NUL bytes", got)
	}
}

type checkerRoundTripperFunc func(*http.Request) (*http.Response, error)

func (f checkerRoundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}
