package sitechecker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGlobalping answers like the real service. Each measurement takes the
// next prepared results and is finished at the second look.
type fakeGlobalping struct {
	mu       sync.Mutex
	requests []map[string]any
	headers  []http.Header
	results  []string
	refuse   func(w http.ResponseWriter, request map[string]any) bool
	looks    map[string]int
}

func (f *fakeGlobalping) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodPost && r.URL.Path == "/v1/measurements" {
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		f.requests, f.headers = append(f.requests, request), append(f.headers, r.Header)
		if f.refuse != nil && f.refuse(w, request) {
			return
		}
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprintf(w, `{"id":"m%d","probesCount":3}`, len(f.requests)-1)
		return
	}
	var index int
	if _, err := fmt.Sscanf(r.URL.Path, "/v1/measurements/m%d", &index); err != nil || index >= len(f.results) {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if f.looks == nil {
		f.looks = make(map[string]int)
	}
	if f.looks[r.URL.Path]++; f.looks[r.URL.Path] == 1 {
		_, _ = w.Write([]byte(`{"id":"x","status":"in-progress","results":[]}`))
		return
	}
	_, _ = fmt.Fprintf(w, `{"id":"x","type":"http","status":"finished","results":[%s]}`, f.results[index])
}

func place(city, country, result string) string {
	return fmt.Sprintf(`{"probe":{"city":%q,"country":%q,"tags":["eyeball-network"]},"result":%s}`, city, country, result)
}

func answered(code int, milliseconds int) string {
	return fmt.Sprintf(`{"status":"finished","rawOutput":"HTTP/1.1 %d","headers":{"set-cookie":["a","b"]},"rawBody":null,"statusCode":%d,"statusCodeName":"x","timings":{"total":%d,"dns":null},"tls":{"authorized":true}}`, code, code, milliseconds)
}

func redirected(to string) string {
	return fmt.Sprintf(`{"status":"finished","headers":{"location":%q},"statusCode":301,"timings":{"total":50},"tls":null}`, to)
}

func failedWith(output, source string) string {
	return fmt.Sprintf(`{"status":"failed","failureSource":%q,"rawOutput":%q}`, source, output)
}

func startFakeGlobalping(t *testing.T, fake *fakeGlobalping) *OtherPlaces {
	t.Helper()
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	return &OtherPlaces{client: server.Client(), baseURL: server.URL, userAgent: "site-checker-test", countries: []string{"UA", "DE", "PL"}, poll: time.Millisecond}
}

func TestOtherPlacesOpenASite(t *testing.T) {
	fake := &fakeGlobalping{results: []string{strings.Join([]string{
		place("Kyiv", "UA", answered(200, 312)), place("Berlin", "DE", answered(500, 90)), place("Warsaw", "PL", failedWith("Request timeout.", "target")),
	}, ",")}}
	places := startFakeGlobalping(t, fake)
	answers, err := places.Ask(t.Context(), "https://КАФЕ.укр:8443/меню", 200, 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	want := []PlaceAnswer{
		{City: "Kyiv", Country: "UA", OK: true, StatusCode: 200, LatencyMS: 312},
		{City: "Berlin", Country: "DE", StatusCode: 500, LatencyMS: 90, Error: "unexpected status 500"},
		{City: "Warsaw", Country: "PL", Error: "timeout"},
	}
	if fmt.Sprint(answers) != fmt.Sprint(want) {
		t.Fatalf("answers = %+v", answers)
	}
	request, _ := json.Marshal(fake.requests[0])
	const wanted = `{"locations":[{"country":"UA","tags":["eyeball-network"]},{"country":"DE","tags":["eyeball-network"]},{"country":"PL","tags":["eyeball-network"]}],` +
		`"measurementOptions":{"port":8443,"protocol":"HTTPS","request":{"method":"GET","path":"/%D0%BC%D0%B5%D0%BD%D1%8E"}},"target":"xn--80akn5b.xn--j1amh","timeout":5,"type":"http"}`
	if string(request) != wanted {
		t.Fatalf("request = %s", request)
	}
	if header := fake.headers[0]; header.Get("User-Agent") != "site-checker-test" || header.Get("Authorization") != "" {
		t.Fatalf("headers = %v", header)
	}
}

func TestOtherPlacesMeetARobotCheck(t *testing.T) {
	const challenge = `{"status":"finished","headers":{"cf-mitigated":"challenge","server":"cloudflare"},"statusCode":403,"timings":{"total":26},"tls":{"authorized":true}}`
	fake := &fakeGlobalping{results: []string{strings.Join([]string{
		place("Dnipro", "UA", challenge), place("Berlin", "DE", answered(429, 30)), place("Warsaw", "PL", answered(404, 40)),
	}, ",")}}
	answers, err := startFakeGlobalping(t, fake).Ask(t.Context(), "https://example.com/", 200, time.Second)
	if err != nil || len(answers) != 3 || answers[0].Error != errRobotCheck || !answers[0].Refused || !answers[1].Refused || answers[2].Refused {
		t.Fatalf("answers = %+v, error = %v", answers, err)
	}
}

func TestOtherPlacesFollowRedirects(t *testing.T) {
	fake := &fakeGlobalping{results: []string{
		strings.Join([]string{place("Kyiv", "UA", redirected("https://www.example.com/")), place("Berlin", "DE", redirected("https://www.example.com/")), place("Lviv", "UA", failedWith("probe trouble", "internal"))}, ","),
		strings.Join([]string{place("Kyiv", "UA", answered(200, 100)), place("Berlin", "DE", answered(200, 200))}, ","),
	}}
	places := startFakeGlobalping(t, fake)
	places.token = "secret"
	answers, err := places.Ask(t.Context(), "http://example.com/", 200, 5*time.Second)
	if err != nil || len(answers) != 2 || !answers[0].OK || !answers[1].OK {
		t.Fatalf("answers = %+v, error = %v", answers, err)
	}
	second := fake.requests[1]
	options, _ := json.Marshal(second["measurementOptions"])
	if second["target"] != "www.example.com" || second["locations"] != "m0" || string(options) != `{"protocol":"HTTPS","request":{"method":"GET"}}` {
		t.Fatalf("the same places must open the next address: %+v", second)
	}
	if fake.headers[0].Get("Authorization") != "Bearer secret" {
		t.Fatal("the key is missing")
	}

	// A circle or a way into a private network ends without an answer.
	circle := place("Kyiv", "UA", redirected("/"))
	fake = &fakeGlobalping{results: []string{circle, circle, circle, circle}}
	if _, err := startFakeGlobalping(t, fake).Ask(t.Context(), "https://example.com/", 200, time.Second); !errors.Is(err, errPlacesNoAnswer) || len(fake.requests) != 4 {
		t.Fatalf("error = %v after %d requests", err, len(fake.requests))
	}
	fake = &fakeGlobalping{results: []string{place("Kyiv", "UA", redirected("http://192.168.1.1/"))}}
	if _, err := startFakeGlobalping(t, fake).Ask(t.Context(), "https://example.com/", 200, time.Second); !errors.Is(err, errPlacesNoAnswer) || len(fake.requests) != 1 {
		t.Fatalf("error = %v after %d requests", err, len(fake.requests))
	}
}

func TestOtherPlacesRefusals(t *testing.T) {
	status := func(code int, header ...string) func(http.ResponseWriter, map[string]any) bool {
		return func(w http.ResponseWriter, _ map[string]any) bool {
			for index := 0; index < len(header); index += 2 {
				w.Header().Set(header[index], header[index+1])
			}
			w.WriteHeader(code)
			return true
		}
	}
	for name, test := range map[string]struct {
		refuse func(http.ResponseWriter, map[string]any) bool
		want   error
		quiet  time.Duration
	}{
		"the hour is used up": {status(http.StatusTooManyRequests, "X-RateLimit-Reset", "900"), errPlacesQuiet, 15 * time.Minute},
		"a long pause":        {status(http.StatusTooManyRequests, "Retry-After", "999999"), errPlacesQuiet, time.Hour},
		"a path needs a key":  {status(http.StatusUnauthorized), errPlacesNeedKey, 0},
		"nobody is there":     {status(http.StatusUnprocessableEntity), errNoProbes, 0},
		"out of order":        {status(http.StatusBadGateway), nil, time.Minute},
	} {
		places := startFakeGlobalping(t, &fakeGlobalping{refuse: test.refuse})
		_, err := places.Ask(t.Context(), "https://example.com/", 200, time.Second)
		if err == nil || (test.want != nil && !errors.Is(err, test.want)) {
			t.Errorf("%s: error = %v", name, err)
		}
		if pause := time.Until(places.quietUntil); places.quiet() != (test.quiet > 0) || (test.quiet > 0 && (pause > test.quiet || pause < test.quiet-time.Minute/2)) {
			t.Errorf("%s: quiet for %s, want %s", name, pause, test.quiet)
		}
	}

	// Without people at home in a country, any computer there will do.
	fake := &fakeGlobalping{results: []string{"", place("Kyiv", "UA", answered(200, 10))}}
	fake.refuse = func(w http.ResponseWriter, request map[string]any) bool {
		if strings.Contains(fmt.Sprint(request["locations"]), "eyeball") {
			w.WriteHeader(http.StatusUnprocessableEntity)
			return true
		}
		return false
	}
	if answers, err := startFakeGlobalping(t, fake).Ask(t.Context(), "https://example.com/", 200, time.Second); err != nil || len(answers) != 1 {
		t.Errorf("answers = %+v, error = %v", answers, err)
	}
}

func TestPrivateAddressesStayAtHome(t *testing.T) {
	for address, want := range map[string]bool{
		"https://example.com/": true, "https://example.com": true, "http://shop.example.co.uk/cart": true, "https://monitor.duckdns.org/": true, "http://1.1.1.1/": true,
		"https://example.com/?token=secret": false, "https://user:password@example.com/": false, "http://192.168.1.10/": false, "http://10.0.0.1/": false,
		"http://127.0.0.1/": false, "http://intranet/": false, "http://printer.local/": false, "http://wiki.corp.internal/": false, "ftp://example.com/": false, "https://com/": false,
	} {
		if got := canAskOtherPlaces(address); got != want {
			t.Errorf("%s: can ask = %t", address, got)
		}
	}
	places := startFakeGlobalping(t, &fakeGlobalping{refuse: func(http.ResponseWriter, map[string]any) bool { t.Error("a private address left"); return false }})
	if _, err := places.Ask(t.Context(), "http://intranet/", 200, time.Second); !errors.Is(err, errPlacesPrivate) {
		t.Errorf("error = %v", err)
	}
	var off *OtherPlaces
	if _, err := off.Ask(t.Context(), "https://example.com/", 200, time.Second); !errors.Is(err, errPlacesOff) {
		t.Errorf("error = %v", err)
	}
}

func TestPlaceErrorWords(t *testing.T) {
	for output, want := range map[string]string{
		"Request timeout - could not finish":     "timeout",
		"getaddrinfo ENOTFOUND nope.example":     "no such host",
		"connect ECONNREFUSED 1.1.1.1:443":       "connection refused",
		"read ECONNRESET":                        "connection reset",
		"unable to verify the first certificate": "certificate problem",
		"  something\n new ":                     "something new",
		"":                                       "no answer",
		strings.Repeat("я", 500):                 strings.Repeat("я", placesErrorText),
	} {
		if got := placeError(output); got != want {
			t.Errorf("%q: %q, want %q", output, got, want)
		}
	}
}

func TestOtherPlacesSetting(t *testing.T) {
	for value, want := range map[string]string{"": "[UA DE PL]", "off": "[]", "OFF": "[]", "us, gb,US": "[US GB]", "usa": "error", "U1": "error", "UA,": "error"} {
		cleanConfigEnv(t)
		if value != "" {
			t.Setenv("OTHER_PLACES", value)
		}
		cfg, err := LoadConfig()
		if (err != nil) != (want == "error") || (err == nil && fmt.Sprint(cfg.OtherPlaces) != want) {
			t.Errorf("%q: places = %v, error = %v", value, cfg.OtherPlaces, err)
		}
		if err == nil && (NewOtherPlaces(cfg, NewNetworkPolicy(cfg)) == nil) != (want == "[]") {
			t.Errorf("%q: wrong service", value)
		}
	}
}

func TestAskCommand(t *testing.T) {
	fake := &fakeGlobalping{results: []string{place("Kyiv", "UA", answered(200, 312)) + "," + place("Berlin", "DE", failedWith("timeout", "target"))}}
	var out bytes.Buffer
	if err := askAboutSite(startFakeGlobalping(t, fake), "example.com", &out); err != nil {
		t.Fatal(err)
	}
	if want := "  Kyiv, UA                 status 200 in 312 ms\n  Berlin, DE               timeout\n"; out.String() != want {
		t.Fatalf("output = %q", out.String())
	}
	if code := runCommand([]string{"ask"}, "test", nil, io.Discard, &out); code != 2 {
		t.Fatalf("code = %d", code)
	}
}

func TestAPIAsksOtherPlaces(t *testing.T) {
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	service := NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{}, discardLogger())
	api := NewAPIHandler(service, "", discardLogger())
	mux := http.NewServeMux()
	api.Register(mux)
	create := func(address string) string {
		monitor, err := repo.Create(t.Context(), MonitorInput{URL: address, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		return monitor.ID
	}
	open, secret := create("http://1.1.1.1/"), create("http://1.1.1.1/?key=1")
	ask := func(id string) (int, string) {
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v1/monitors/"+id+"/elsewhere", nil))
		return recorder.Code, recorder.Body.String()
	}
	if code, body := ask(open); code != http.StatusServiceUnavailable || !strings.Contains(body, "other_places_unavailable") {
		t.Fatalf("turned off: %d %s", code, body)
	}
	api.SetOtherPlaces(startFakeGlobalping(t, &fakeGlobalping{results: []string{place("Kyiv", "UA", answered(200, 312))}}))
	if code, body := ask(open); code != http.StatusOK || strings.TrimSpace(body) != `{"places":[{"city":"Kyiv","country":"UA","ok":true,"status_code":200,"latency_ms":312}]}` {
		t.Fatalf("answer: %d %s", code, body)
	}
	if code, body := ask(secret); code != http.StatusUnprocessableEntity || !strings.Contains(body, "other_places_private") {
		t.Fatalf("an address with a query: %d %s", code, body)
	}
	if code, _ := ask("mon_missing"); code != http.StatusNotFound {
		t.Fatalf("missing site: %d", code)
	}
}
