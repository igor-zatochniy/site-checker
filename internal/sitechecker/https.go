package sitechecker

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme"
	"golang.org/x/crypto/acme/autocert"
)

const certificateFolder = "certificates"

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]*[a-z0-9]$`)

func validateDomain(domain string) error {
	if len(domain) > 253 || !domainPattern.MatchString(domain) {
		return errors.New("it must be a name such as checks.example.com, without https:// and a port")
	}
	return nil
}

// runHTTPS serves the panel to the internet with a certificate from Let's
// Encrypt, which it gets and renews by itself.
func runHTTPS(ctx context.Context, cfg Config, handler http.Handler, logger *slog.Logger) (<-chan error, error) {
	manager := &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(cfg.HTTPSDomain),
		Cache:      autocert.DirCache(filepath.Join(cfg.DataDir, certificateFolder)),
		Client:     &acme.Client{DirectoryURL: cfg.ACMEDirectoryURL, UserAgent: "site-checker"},
	}
	tlsConfig := manager.TLSConfig()
	tlsConfig.MinVersion = tls.VersionTLS12
	tlsConfig.GetCertificate = tellAboutCertificate(manager, cfg.HTTPSDomain, logger)

	listener, err := net.Listen("tcp", cfg.HTTPSAddr)
	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", cfg.HTTPSAddr, err)
	}
	redirects, err := net.Listen("tcp", cfg.HTTPSRedirectAddr)
	if err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("listen on %s: %w", cfg.HTTPSRedirectAddr, err)
	}
	server := func(handler http.Handler) *http.Server {
		return &http.Server{
			Handler:           handler,
			ReadTimeout:       10 * time.Second,
			ReadHeaderTimeout: 5 * time.Second,
			WriteTimeout:      responseWriteTimeout(cfg),
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    int(cfg.MaxHeaderBytes),
			ErrorLog:          log.New(withoutHandshakes{logger}, "", 0),
		}
	}
	servers := map[*http.Server]net.Listener{
		server(onlyForPeople(handler)):   tls.NewListener(listener, tlsConfig),
		server(manager.HTTPHandler(nil)): redirects,
	}
	logger.Info("HTTPS started", "domain", cfg.HTTPSDomain, "addr", listener.Addr().String())

	results := make(chan error, len(servers))
	for server, listener := range servers {
		go func() { results <- server.Serve(listener) }()
	}
	done := make(chan error, 1)
	go func() {
		var failed error
		running := len(servers)
		select {
		case failed = <-results:
			running--
		case <-ctx.Done():
		}
		stopping, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for server := range servers {
			if err := server.Shutdown(stopping); err != nil {
				_ = server.Close()
			}
		}
		for range running {
			<-results
		}
		done <- failed
	}()
	return done, nil
}

// onlyForPeople hides what is meant for the tools of the operator and tells
// browsers to use HTTPS from now on.
func onlyForPeople(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/metrics" || r.URL.Path == "/readyz" || strings.HasPrefix(r.URL.Path, "/debug/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		next.ServeHTTP(w, r)
	})
}

// tellAboutCertificate reports trouble with the own domain, but not the many
// scanners of the internet that ask for other names or for none.
func tellAboutCertificate(manager *autocert.Manager, domain string, logger *slog.Logger) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var mu sync.Mutex
	var told time.Time
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		certificate, err := manager.GetCertificate(hello)
		if err == nil || !strings.EqualFold(strings.TrimSuffix(hello.ServerName, "."), domain) {
			return certificate, err
		}
		mu.Lock()
		defer mu.Unlock()
		if time.Since(told) > time.Minute {
			told = time.Now()
			logger.Warn("There is no certificate yet. The domain must lead to this server, and the ports 80 and 443 must be open", "domain", domain, "error", err)
		}
		return nil, err
	}
}

// withoutHandshakes leaves broken TLS handshakes out of the log: every scanner
// of the internet causes some.
type withoutHandshakes struct {
	logger *slog.Logger
}

func (l withoutHandshakes) Write(line []byte) (int, error) {
	if text := strings.TrimSpace(string(line)); !strings.Contains(text, "TLS handshake error") {
		l.logger.Warn("HTTPS trouble", "error", text)
	}
	return len(line), nil
}
