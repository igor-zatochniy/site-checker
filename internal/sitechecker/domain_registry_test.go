package sitechecker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRegisteredDomain(t *testing.T) {
	for address, want := range map[string]string{
		"https://www.example.com/shop?id=1": "example.com",
		"https://example.co.uk":             "example.co.uk",
		"https://shop.example.com.ua:443/":  "example.com.ua",
		"https://КАФЕ.укр/":                 "xn--80akn5b.xn--j1amh",
		"https://EXAMPLE.com./":             "example.com",
		"https://example.duckdns.org/":      "",
		"https://example.github.io/":        "",
		"http://1.1.1.1/":                   "",
		"http://[2606:4700::1111]/":         "",
		"http://com/":                       "",
		"http://localhost/":                 "",
		"http://a_b.example.com/":           "example.com",
		":":                                 "",
	} {
		if got := registeredDomain(address); got != want {
			t.Errorf("%s: domain = %q, want %q", address, got, want)
		}
	}
}

func TestDomainRegistries(t *testing.T) {
	lists := 0
	var server *httptest.Server
	server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dns.json":
			lists++
			_, _ = w.Write([]byte(`{"services":[[["com","net"],["http://old.example/","` + server.URL + `/com/v1/"]],[["ua"],["` + server.URL + `"]],[["broken"]]]}`))
		case "/com/v1/domain/example.com":
			if r.Header.Get("Accept") == "" || r.Header.Get("User-Agent") == "" {
				t.Errorf("headers = %v", r.Header)
			}
			_, _ = w.Write([]byte(`{"events":[{"eventAction":"registration","eventDate":"2015-11-03T00:00:00Z"},{"eventAction":"expiration","eventDate":"2027-11-03T10:00:00Z"}]}`))
		case "/domain/example.ua":
			_, _ = w.Write([]byte(`{"events":[{"eventAction":"Expiration","eventDate":"2027-09-23T17:25:54+03:00"}]}`))
		case "/com/v1/domain/quiet.com":
			_, _ = w.Write([]byte(`{"events":[]}`))
		case "/com/v1/domain/busy.com":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/com/v1/domain/words.com":
			_, _ = w.Write([]byte(`<html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	registries := &DomainRegistries{client: server.Client(), userAgent: "test", listURL: server.URL + "/dns.json"}
	for domain, test := range map[string]struct {
		want   string
		failed bool
	}{
		"example.com": {want: "2027-11-03T10:00:00Z"},
		"example.ua":  {want: "2027-09-23T14:25:54Z"},
		"quiet.com":   {}, "free.com": {}, "example.de": {},
		"busy.com": {failed: true}, "words.com": {failed: true},
	} {
		record, err := registries.Lookup(t.Context(), domain)
		got := ""
		if !record.ExpiresAt.IsZero() {
			got = record.ExpiresAt.Format(time.RFC3339)
		}
		if got != test.want || (err != nil) != test.failed || record.Name != domain {
			t.Errorf("%s: record = %+v, error = %v", domain, record, err)
		}
	}
	if record, err := registries.Lookup(t.Context(), "xn--80akn5b.xn--j1amh"); err != nil || record.Name != "кафе.укр" {
		t.Errorf("record = %+v, error = %v", record, err)
	}
	if lists != 1 {
		t.Errorf("the list of registries was loaded %d times", lists)
	}
	offline := &DomainRegistries{client: server.Client(), listURL: server.URL + "/missing"}
	if _, err := offline.Lookup(t.Context(), "example.com"); err == nil {
		t.Error("a missing list must be an error, so that the program asks again soon")
	}
	// An old list is better than none.
	registries.listURL, registries.loadedAt = server.URL+"/missing", time.Now().Add(-2*registryListAge)
	if record, err := registries.Lookup(t.Context(), "example.com"); err != nil || record.ExpiresAt.IsZero() {
		t.Errorf("record = %+v, error = %v", record, err)
	}
}

type fakeRegistries map[string]error

func (f fakeRegistries) Lookup(_ context.Context, domain string) (DomainRecord, error) {
	err := f[domain]
	f[domain+" asked"] = errors.Join(f[domain+" asked"], errors.New("once"))
	return DomainRecord{Name: domain, ExpiresAt: time.Now().Add(1000 * time.Hour)}, err
}

func TestLookUpDomains(t *testing.T) {
	cfg := testCheckerConfig(t)
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(cfg))
	for _, address := range []string{"https://example.com/", "https://www.example.com/shop", "https://busy.com/", "http://1.1.1.1/"} {
		if _, err := repo.Create(t.Context(), MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200}); err != nil {
			t.Fatal(err)
		}
	}
	registries := fakeRegistries{"busy.com": errors.New("busy")}
	for range 2 {
		if err := lookUpDomains(t.Context(), repo, registries, 0, discardLogger()); err != nil {
			t.Fatal(err)
		}
	}
	monitors, _, _ := repo.List(t.Context(), 0, 10)
	for _, monitor := range monitors {
		shared, busy := strings.Contains(monitor.URL, "example.com"), strings.Contains(monitor.URL, "busy")
		if (monitor.Domain == "example.com") != shared || monitor.DomainExpiresAt.IsZero() == shared || monitor.DomainCheckedAt.IsZero() != busy {
			t.Errorf("site = %+v", monitor)
		}
	}
	if index := slices.IndexFunc(monitors, func(monitor Monitor) bool { return strings.Contains(monitor.URL, "busy") }); monitors[index].Domain != "busy.com" {
		t.Errorf("nobody would see that the registry is silent: %+v", monitors[index])
	}
	for _, domain := range []string{"example.com", "busy.com"} {
		if asked := registries[domain+" asked"]; asked == nil || asked.Error() != "once" {
			t.Errorf("%s was asked about: %v", domain, asked)
		}
	}
}
