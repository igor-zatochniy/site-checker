package sitechecker

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestCheckRedirectDoesNotForwardMonitorURLSecrets(t *testing.T) {
	referers := make(chan string, 1)
	destination := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		referers <- r.Referer()
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	source := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusFound)
	}))
	defer source.Close()

	cfg := testCheckerConfig(t)
	cfg.AllowPrivateNetworks = true
	cfg.MaxRedirects = 3
	cfg.AllowedPorts = make(map[int]struct{})
	for _, endpoint := range []string{source.URL, destination.URL} {
		parsed, err := url.Parse(endpoint)
		if err != nil {
			t.Fatal(err)
		}
		port, err := strconv.Atoi(parsed.Port())
		if err != nil {
			t.Fatal(err)
		}
		cfg.AllowedPorts[port] = struct{}{}
	}
	client := NewCheckHTTPClient(cfg, NewNetworkPolicy(cfg))
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = source.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, source.URL+"/private-secret-path?token=query-secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("redirected status = %d, want 200", response.StatusCode)
	}
	select {
	case referer := <-referers:
		if referer != "" {
			t.Fatalf("redirect forwarded monitor URL in Referer: %q", referer)
		}
	case <-ctx.Done():
		t.Fatal("redirect destination was not called")
	}
}

func TestNetworkPolicyPinsValidatedDNSAnswerForDial(t *testing.T) {
	resolver := &sequenceIPResolver{answers: [][]netip.Addr{
		{netip.MustParseAddr("93.184.216.34")},
		{netip.MustParseAddr("127.0.0.1")},
	}}
	dialer := &recordingNetworkDialer{}
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{80: {}}})
	policy.resolver = resolver
	policy.dialer = dialer

	conn, err := policy.DialContext(t.Context(), "tcp", "rebind.example:80")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if resolver.calls != 1 {
		t.Fatalf("DNS lookups during dial = %d, want exactly 1", resolver.calls)
	}
	if dialer.address != "93.184.216.34:80" {
		t.Fatalf("dial address = %q, want validated public IP literal", dialer.address)
	}
	if _, err := policy.ResolveAllowedIPs(t.Context(), "rebind.example"); err == nil {
		t.Fatal("second rebinding answer to loopback was accepted")
	}
}

func TestNetworkPolicyFiltersPrivateAddressesFromMultiAAnswer(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{443: {}}})
	policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("93.184.216.34"),
		netip.MustParseAddr("169.254.169.254"),
	}}}
	dialer := &recordingNetworkDialer{}
	policy.dialer = dialer

	conn, err := policy.DialContext(t.Context(), "tcp", "multi-a.example:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if dialer.address != "93.184.216.34:443" {
		t.Fatalf("dial address = %q, want only allowed public address", dialer.address)
	}
}

func TestNetworkPolicyFallsBackAfterPerAddressTimeout(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{443: {}}})
	policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{{
		netip.MustParseAddr("93.184.216.34"),
		netip.MustParseAddr("1.1.1.1"),
	}}}
	dialer := &timeoutThenSuccessDialer{}
	policy.dialer = dialer

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	conn, err := policy.DialContext(ctx, "tcp", "multi-a.example:443")
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if ctx.Err() != nil {
		t.Fatalf("parent context expired before fallback succeeded: %v", ctx.Err())
	}
	if len(dialer.addresses) != 2 || dialer.addresses[1] != "1.1.1.1:443" {
		t.Fatalf("dial attempts = %v, want timed-out first IP then healthy second IP", dialer.addresses)
	}
}

func TestCheckClientOpensNewConnectionForEveryCheck(t *testing.T) {
	for _, enableHTTP2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("http2=%t", enableHTTP2), func(t *testing.T) {
			var opened atomic.Int32
			target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if gotHTTP2 := r.ProtoMajor == 2; gotHTTP2 != enableHTTP2 {
					t.Errorf("request protocol = %s, want HTTP/2 = %t", r.Proto, enableHTTP2)
				}
				_, _ = w.Write([]byte("ok"))
			}))
			target.EnableHTTP2 = enableHTTP2
			target.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					opened.Add(1)
				}
			}
			target.StartTLS()
			defer target.Close()

			parsed, err := url.Parse(target.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(parsed.Port())
			if err != nil {
				t.Fatal(err)
			}
			cfg := testCheckerConfig(t)
			cfg.AllowPrivateNetworks = true
			cfg.AllowedPorts = map[int]struct{}{port: {}}
			client := NewCheckHTTPClient(cfg, NewNetworkPolicy(cfg))
			client.Transport.(*http.Transport).TLSClientConfig.RootCAs = target.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
			checker := NewChecker(client, cfg, nil)

			for range 3 {
				if result := checker.Check(t.Context(), CheckJob{URL: target.URL}); !result.Healthy {
					t.Fatalf("check failed: %s", result.Error)
				}
			}
			if got := opened.Load(); got != 3 {
				t.Fatalf("connections opened for 3 checks = %d, want 3", got)
			}

			if err := target.Listener.Close(); err != nil {
				t.Fatal(err)
			}
			if result := checker.Check(t.Context(), CheckJob{URL: target.URL}); result.Healthy {
				t.Fatal("check passed although the target refuses new connections")
			}
		})
	}
}

func TestRedirectHostnameIsResolvedThroughSSRFPolicy(t *testing.T) {
	policy := NewNetworkPolicy(Config{MaxRedirects: 3, AllowedPorts: map[int]struct{}{80: {}}})
	policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{{netip.MustParseAddr("169.254.169.254")}}}
	redirectURL, err := url.Parse("http://redirect-to-metadata.example/latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.CheckRedirect(&http.Request{URL: redirectURL}, []*http.Request{{}}); err != nil {
		t.Fatalf("syntactically valid redirect hostname was rejected before DNS: %v", err)
	}
	if _, err := policy.DialContext(t.Context(), "tcp", "redirect-to-metadata.example:80"); err == nil {
		t.Fatal("redirect hostname resolving to metadata address was dialed")
	}
}

type sequenceIPResolver struct {
	answers [][]netip.Addr
	calls   int
}

func (r *sequenceIPResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	if r.calls >= len(r.answers) {
		return nil, fmt.Errorf("unexpected DNS lookup %d", r.calls+1)
	}
	answer := append([]netip.Addr(nil), r.answers[r.calls]...)
	r.calls++
	return answer, nil
}

type recordingNetworkDialer struct {
	address string
}

func (d *recordingNetworkDialer) DialContext(_ context.Context, _, address string) (net.Conn, error) {
	d.address = address
	client, server := net.Pipe()
	_ = server.Close()
	return client, nil
}

type timeoutThenSuccessDialer struct {
	addresses []string
}

func (d *timeoutThenSuccessDialer) DialContext(ctx context.Context, _, address string) (net.Conn, error) {
	d.addresses = append(d.addresses, address)
	if len(d.addresses) == 1 {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	client, server := net.Pipe()
	_ = server.Close()
	return client, nil
}

func TestNetworkPolicyBlocksPrivateAndMetadataAddresses(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{80: {}, 443: {}}})

	blocked := []string{
		"http://127.0.0.1",
		"http://10.0.0.1",
		"http://172.16.0.1",
		"http://192.168.1.1",
		"http://169.254.169.254",
		"http://[::1]",
		"http://localhost",
		"http://service.localhost",
	}
	for _, raw := range blocked {
		if err := policy.ValidateURL(raw); err == nil {
			t.Fatalf("ValidateURL(%q) returned nil error", raw)
		}
	}
}

func TestNetworkPolicyBlocksLocalUseNAT64Prefix(t *testing.T) {
	policy := NewNetworkPolicy(Config{
		MaxRedirects: 3,
		AllowedPorts: map[int]struct{}{80: {}, 443: {}},
	})
	translatedPrivateIP := netip.MustParseAddr("64:ff9b:1:fffe::a00:1")

	if policy.IsAllowedIP(translatedPrivateIP) {
		t.Fatal("local-use NAT64 address was allowed")
	}
	if err := policy.ValidateURL("http://[64:ff9b:1:fffe::a00:1]/"); err == nil {
		t.Fatal("NAT64 literal URL was allowed")
	}

	policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{
		{translatedPrivateIP},
		{translatedPrivateIP},
	}}
	if _, err := policy.ResolveAllowedIPs(t.Context(), "nat64.example"); err == nil {
		t.Fatal("DNS result from local-use NAT64 prefix was allowed")
	}
	redirectURL, err := url.Parse("http://nat64.example/")
	if err != nil {
		t.Fatal(err)
	}
	if err := policy.CheckRedirect(&http.Request{URL: redirectURL}, []*http.Request{{}}); err != nil {
		t.Fatalf("syntactically valid NAT64 redirect was rejected before DNS: %v", err)
	}
	if _, err := policy.DialContext(t.Context(), "tcp", "nat64.example:80"); err == nil {
		t.Fatal("redirect hostname resolving to local-use NAT64 address was dialed")
	}

	trustedPolicy := NewNetworkPolicy(Config{
		AllowPrivateNetworks: true,
		AllowedPorts:         map[int]struct{}{80: {}, 443: {}},
	})
	if !trustedPolicy.IsAllowedIP(translatedPrivateIP) {
		t.Fatal("trusted private-network policy unexpectedly blocked NAT64 address")
	}
}

func TestNetworkPolicyBlocksPrivateWellKnownNAT64Destinations(t *testing.T) {
	for _, address := range []string{
		"64:ff9b::a00:5", "64:ff9b::ac10:1", "64:ff9b::c0a8:1",
		"64:ff9b::7f00:1", "64:ff9b::a9fe:a9fe", "64:ff9b::6440:1",
		"64:ff9b::c000:201", "64:ff9b::e000:1", "64:ff9b::",
	} {
		t.Run(address, func(t *testing.T) {
			policy := NewNetworkPolicy(Config{MaxRedirects: 3})
			ip := netip.MustParseAddr(address)
			if policy.IsAllowedIP(ip) {
				t.Fatal("translated forbidden IPv4 destination was allowed")
			}
			if err := policy.ValidateURL("http://[" + address + "]/"); err == nil {
				t.Fatal("NAT64 literal bypassed URL validation")
			}
			dialer := &recordingNetworkDialer{}
			policy.dialer = dialer
			if conn, err := policy.DialContext(t.Context(), "tcp", net.JoinHostPort(address, "80")); err == nil {
				conn.Close()
				t.Fatal("NAT64 literal reached the dialer")
			}
			policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{{ip}}}
			redirectURL, err := url.Parse("http://nat64.example/next")
			if err != nil {
				t.Fatal(err)
			}
			if err := policy.CheckRedirect(&http.Request{URL: redirectURL}, []*http.Request{{}}); err != nil {
				t.Fatal(err)
			}
			if conn, err := policy.DialContext(t.Context(), "tcp", "nat64.example:80"); err == nil {
				conn.Close()
				t.Fatal("NAT64 DNS/redirect destination reached the dialer")
			}
			if dialer.address != "" {
				t.Fatalf("forbidden translated destination was dialed: %s", dialer.address)
			}
		})
	}
}

func TestNetworkPolicyPreservesPublicNAT64AndExplicitPrivateTrust(t *testing.T) {
	policy := NewNetworkPolicy(Config{})
	public := netip.MustParseAddr("64:ff9b::101:101")
	private := netip.MustParseAddr("64:ff9b::a00:5")
	policy.resolver = &sequenceIPResolver{answers: [][]netip.Addr{{private, public}}}
	dialer := &recordingNetworkDialer{}
	policy.dialer = dialer
	conn, err := policy.DialContext(t.Context(), "tcp", "nat64.example:443")
	if err != nil {
		t.Fatal(err)
	}
	conn.Close()
	if dialer.address != "[64:ff9b::101:101]:443" {
		t.Fatalf("dialed %q, want the original public NAT64 address", dialer.address)
	}
	trusted := NewNetworkPolicy(Config{AllowPrivateNetworks: true})
	if !trusted.IsAllowedIP(private) {
		t.Fatal("explicit private-network trust was not preserved")
	}
	for _, address := range []string{"64:ff9b::", "64:ff9b::e000:1"} {
		if trusted.IsAllowedIP(netip.MustParseAddr(address)) {
			t.Fatal("unspecified or multicast translated destination was allowed")
		}
	}
}

func TestNetworkPolicyAllowsPublicHTTPAndHTTPS(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{80: {}, 443: {}}})

	for _, raw := range []string{"https://example.com", "http://1.1.1.1"} {
		if err := policy.ValidateURL(raw); err != nil {
			t.Fatalf("ValidateURL(%q) returned error: %v", raw, err)
		}
	}
}

func TestNetworkPolicyBlocksUnexpectedPortsAndSchemes(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{80: {}, 443: {}}})

	for _, raw := range []string{"https://example.com:8443", "file:///etc/passwd", "https://user@example.com"} {
		if err := policy.ValidateURL(raw); err == nil {
			t.Fatalf("ValidateURL(%q) returned nil error", raw)
		}
	}
}

func TestCheckRedirectBlocksUnsafeTargets(t *testing.T) {
	policy := NewNetworkPolicy(Config{
		MaxRedirects: 3,
		AllowedPorts: map[int]struct{}{
			80:  {},
			443: {},
		},
	})
	target, err := url.Parse("http://169.254.169.254/latest/meta-data")
	if err != nil {
		t.Fatal(err)
	}

	err = policy.CheckRedirect(&http.Request{URL: target}, []*http.Request{{}})
	if err == nil {
		t.Fatal("CheckRedirect returned nil error for metadata IP")
	}
}

func TestCheckRedirectAllowsExactlyConfiguredRedirectCount(t *testing.T) {
	target, err := url.Parse("https://example.com/next")
	if err != nil {
		t.Fatal(err)
	}
	request := &http.Request{URL: target}

	policy := NewNetworkPolicy(Config{
		MaxRedirects: 1,
		AllowedPorts: map[int]struct{}{443: {}},
	})
	if err := policy.CheckRedirect(request, []*http.Request{{}}); err != nil {
		t.Fatalf("first redirect was rejected: %v", err)
	}
	if err := policy.CheckRedirect(request, []*http.Request{{}, {}}); err == nil {
		t.Fatal("second redirect was allowed with MAX_REDIRECTS=1")
	}

	policy = NewNetworkPolicy(Config{
		MaxRedirects: 0,
		AllowedPorts: map[int]struct{}{443: {}},
	})
	if err := policy.CheckRedirect(request, []*http.Request{{}}); err == nil {
		t.Fatal("redirect was allowed with MAX_REDIRECTS=0")
	}
}

func TestCheckRedirectErrorDoesNotExposeURLSecrets(t *testing.T) {
	const (
		secretPath     = "SECRET_PATH"
		secretQuery    = "SECRET_QUERY"
		secretFragment = "SECRET_FRAGMENT"
	)
	target, err := url.Parse("http://127.0.0.1/" + secretPath + "?token=" + secretQuery + "#" + secretFragment)
	if err != nil {
		t.Fatal(err)
	}
	policy := NewNetworkPolicy(Config{
		MaxRedirects: 3,
		AllowedPorts: map[int]struct{}{80: {}},
	})

	err = policy.CheckRedirect(&http.Request{URL: target}, []*http.Request{{}})
	if err == nil {
		t.Fatal("CheckRedirect returned nil for loopback redirect")
	}
	for _, secret := range []string{secretPath, secretQuery, secretFragment} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("redirect error leaked URL secret %q: %v", secret, err)
		}
	}
}

func TestNetworkPolicyIPClassification(t *testing.T) {
	policy := NewNetworkPolicy(Config{AllowedPorts: map[int]struct{}{80: {}, 443: {}}})

	if policy.IsAllowedIP(netip.MustParseAddr("169.254.169.254")) {
		t.Fatal("metadata IP is allowed")
	}
	if !policy.IsAllowedIP(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("public IP is blocked")
	}
}

func TestCheckHTTPClientUsesPerMonitorContextTimeout(t *testing.T) {
	cfg := Config{
		HTTPTimeout: 5 * time.Second,
		WorkerCount: 1,
		AllowedPorts: map[int]struct{}{
			80:  {},
			443: {},
		},
	}
	client := NewCheckHTTPClient(cfg, NewNetworkPolicy(cfg))
	if client.Timeout != 0 {
		t.Fatalf("check client timeout = %s, want zero so monitor context owns the timeout", client.Timeout)
	}
}

func TestNetworkPolicyRejectsProxyOutsidePrivateNetworkTrust(t *testing.T) {
	policy := NewNetworkPolicy(Config{
		AllowProxyEnv: true,
		AllowedPorts:  map[int]struct{}{80: {}, 443: {}},
	})
	req, err := http.NewRequest(http.MethodGet, "https://example.com", nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := policy.Proxy(req); err == nil {
		t.Fatal("Proxy returned nil error outside private-network trust mode")
	}
}
