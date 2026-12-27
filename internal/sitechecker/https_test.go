package sitechecker

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPublicAddressHidesWhatIsForTools(t *testing.T) {
	handler := onlyForPeople(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	for path, want := range map[string]int{
		"/":                    http.StatusOK,
		"/healthz":             http.StatusOK,
		"/api/v1/overview":     http.StatusOK,
		"/metrics":             http.StatusNotFound,
		"/readyz":              http.StatusNotFound,
		"/debug/pprof/profile": http.StatusNotFound,
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != want {
			t.Errorf("%s = %d, want %d", path, response.Code, want)
		}
		if want == http.StatusOK && response.Header().Get("Strict-Transport-Security") == "" {
			t.Errorf("%s does not ask for HTTPS", path)
		}
	}
}

func TestHTTPSAnswersOnlyForItsDomain(t *testing.T) {
	directory := httptest.NewServer(http.NotFoundHandler())
	defer directory.Close()
	freeAddress := func() string {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		return listener.Addr().String()
	}
	cfg := Config{
		HTTPSDomain: "checks.example.com", HTTPSAddr: freeAddress(), HTTPSRedirectAddr: freeAddress(),
		ACMEDirectoryURL: directory.URL, DataDir: t.TempDir(), MaxHeaderBytes: 1 << 20,
	}
	ctx, stop := context.WithCancel(t.Context())
	var said lockedText
	done, err := runHTTPS(ctx, cfg, http.NotFoundHandler(), slog.New(slog.NewTextHandler(&said, nil)))
	if err != nil {
		t.Fatal(err)
	}

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, _ := http.NewRequest(http.MethodGet, "http://"+cfg.HTTPSRedirectAddr+"/monitors", nil)
	request.Host = "checks.example.com"
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, response.Body)
	_ = response.Body.Close()
	if got := response.Header.Get("Location"); got != "https://checks.example.com/monitors" {
		t.Errorf("redirect = %d to %q", response.StatusCode, got)
	}

	for _, name := range []string{"other.example.com", "checks.example.com"} {
		if connection, err := tls.Dial("tcp", cfg.HTTPSAddr, &tls.Config{ServerName: name}); err == nil {
			_ = connection.Close()
			t.Errorf("%s has a certificate from nowhere", name)
		}
	}
	// Only the own domain is worth a line in the log.
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(said.String(), "There is no certificate yet") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := strings.Count(said.String(), "There is no certificate yet"); got != 1 {
		t.Errorf("%d lines about certificates, want 1:\n%s", got, said.String())
	}

	stop()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("HTTPS did not stop")
	}

	busy, err := net.Listen("tcp", cfg.HTTPSRedirectAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	if _, err := runHTTPS(t.Context(), cfg, http.NotFoundHandler(), slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("started without the address for redirects")
	}
	again, err := net.Listen("tcp", cfg.HTTPSAddr)
	if err != nil {
		t.Fatalf("the first address stayed busy: %v", err)
	}
	_ = again.Close()
}

type lockedText struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedText) Write(line []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(line)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}
