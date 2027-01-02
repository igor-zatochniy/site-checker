package sitechecker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInMemorySiteWatch(t *testing.T) {
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	assertSiteWatch(t, t.Context(), repo, repo.store.ageChecks)
}

func TestFileSiteWatch(t *testing.T) {
	repo := openTestFileRepository(t, t.TempDir())
	assertSiteWatch(t, t.Context(), repo, repo.store.ageChecks)
}

// ageChecks moves the history into the past, as if the time had gone by.
func (s *MonitorStore) ageChecks(by time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, records := range s.checks {
		for index := range records {
			records[index].CheckedAt = records[index].CheckedAt.Add(-by)
		}
	}
}

type watchTestRepository interface {
	alertTestRepository
	DomainRepository
}

// assertSiteWatch follows a site through everything that people hear about
// before it stops. Every storage tells the same story.
func assertSiteWatch(t *testing.T, ctx context.Context, repo watchTestRepository, age func(time.Duration)) {
	t.Helper()
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelWebhook}, FailureThreshold: 2}
	limit := 1000
	site, err := repo.Create(ctx, MonitorInput{
		URL: "http://1.1.1.1/watch", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200, ExpectedText: "  Add to cart ", SlowAfterMS: &limit,
	})
	if err != nil || site.ExpectedText != "Add to cart" || site.SlowAfterMS != 1000 {
		t.Fatalf("site = %+v, error = %v", site, err)
	}
	usual, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/usual", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil || usual.SlowAfterMS != defaultSlowAfterMS {
		t.Fatalf("site without a limit = %+v, error = %v", usual, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	certificate := SiteCertificate{}
	check := func(latency int64) Monitor {
		t.Helper()
		addTestRecord(t, ctx, repo, site, CheckRecord{StatusCode: 200, LatencyMS: latency, Success: true, Certificate: certificate}, policy)
		monitor, err := repo.Get(ctx, site.ID)
		if err != nil {
			t.Fatal(err)
		}
		return monitor
	}
	// heard returns the messages since the last call.
	heard := func() []AlertPayload {
		t.Helper()
		events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
		if err != nil {
			t.Fatal(err)
		}
		var payloads []AlertPayload
		for _, event := range events {
			if event.IncidentID != "" || event.MonitorID != site.ID || event.Payload.URL != site.URL {
				t.Fatalf("message = %+v", event)
			}
			if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
				t.Fatal(err)
			}
			payloads = append(payloads, event.Payload)
		}
		return payloads
	}
	nothing := func(when string) {
		t.Helper()
		if payloads := heard(); len(payloads) != 0 {
			t.Fatalf("%s: messages = %+v", when, payloads)
		}
	}
	one := func(event string) AlertPayload {
		t.Helper()
		payloads := heard()
		if len(payloads) != 1 || payloads[0].EventType != event {
			t.Fatalf("messages = %+v, want one %s", payloads, event)
		}
		return payloads[0]
	}

	// A certificate that did not renew itself.
	certificate = SiteCertificate{IssuedAt: now.AddDate(0, 0, -30), ExpiresAt: now.AddDate(0, 0, 60)}
	if monitor := check(100); !monitor.CertificateExpiresAt.Equal(certificate.ExpiresAt) || !monitor.CertificateIssuedAt.Equal(certificate.IssuedAt) {
		t.Fatalf("certificate in the site = %+v", monitor)
	}
	nothing("a fresh certificate")
	certificate = SiteCertificate{IssuedAt: now.AddDate(0, 0, -80), ExpiresAt: now.AddDate(0, 0, 10)}
	check(100)
	if payload := one(alertEventCertificateExpiring); !payload.ExpiresAt.Equal(certificate.ExpiresAt) {
		t.Fatalf("message = %+v", payload)
	}
	check(100)
	nothing("the same certificate again")
	addTestCheck(t, ctx, repo, site, false, 5, AlertPolicy{})
	if monitor, _ := repo.Get(ctx, site.ID); !monitor.CertificateExpiresAt.IsZero() {
		t.Fatal("a site that answered without HTTPS has no certificate")
	}
	certificate = SiteCertificate{IssuedAt: now.AddDate(0, 0, -87), ExpiresAt: now.AddDate(0, 0, 3).Add(-time.Hour)}
	check(100)
	one(alertEventCertificateExpiring)
	certificate = SiteCertificate{IssuedAt: now, ExpiresAt: now.AddDate(0, 0, 90)}
	check(100)
	nothing("a renewed certificate")

	// The registry tells about the domain once a day.
	due, err := repo.ClaimDomainLookups(ctx, 10, time.Hour)
	if err != nil || len(due) != 2 {
		t.Fatalf("sites to look up = %+v, error = %v", due, err)
	}
	if again, err := repo.ClaimDomainLookups(ctx, 10, time.Hour); err != nil || len(again) != 0 {
		t.Fatalf("sites to look up again = %+v, error = %v", again, err)
	}
	ends := now.AddDate(0, 0, 20)
	if err := repo.StoreDomain(ctx, site, DomainRecord{Name: "example.com", ExpiresAt: ends}, time.Hour); err != nil {
		t.Fatal(err)
	}
	nothing("before the next check")
	if monitor := check(100); monitor.Domain != "example.com" || !monitor.DomainExpiresAt.Equal(ends) || monitor.DomainCheckedAt.IsZero() {
		t.Fatalf("domain in the site = %+v", monitor)
	}
	if payload := one(alertEventDomainExpiring); payload.Domain != "example.com" || !payload.ExpiresAt.Equal(ends) {
		t.Fatalf("message = %+v", payload)
	}
	check(100)
	nothing("the same domain again")

	// Slow answers for a quarter of an hour.
	age(time.Hour)
	check(2500)
	nothing("one slow answer")
	age(5 * time.Minute)
	check(1500)
	age(4 * time.Minute)
	if monitor := check(2000); monitor.SlowSince.IsZero() || time.Since(monitor.SlowSince) < 8*time.Minute {
		t.Fatalf("slow since %s", monitor.SlowSince)
	}
	if payload := one(alertEventResponseSlow); payload.LatencyMS != 2000 || payload.SlowAfterMS != 1000 || payload.StartedAt.IsZero() {
		t.Fatalf("message = %+v", payload)
	}
	check(2000)
	nothing("still slow")
	check(100)
	nothing("one fast answer")
	age(16 * time.Minute)
	check(200)
	age(10 * time.Minute)
	check(300)
	if monitor := check(250); !monitor.SlowSince.IsZero() {
		t.Fatalf("still slow since %s", monitor.SlowSince)
	}
	if payload := one(alertEventResponseRecovery); payload.LatencyMS != 250 || payload.ResolvedAt.Sub(payload.StartedAt) < time.Minute {
		t.Fatalf("message = %+v", payload)
	}

	// Nobody hears about slow answers after somebody raised the limit.
	age(time.Hour)
	check(2000)
	age(12 * time.Minute)
	check(2000)
	check(2000)
	one(alertEventResponseSlow)
	higher := 5000
	if monitor, err := repo.Update(ctx, site.ID, MonitorPatch{SlowAfterMS: &higher}); err != nil || !monitor.SlowSince.IsZero() || monitor.LastCheckedAt.IsZero() {
		t.Fatalf("site = %+v, error = %v", monitor, err)
	}
	check(2000)
	nothing("a higher limit")

	// Another address starts from the beginning.
	address := "http://1.1.1.1/moved"
	moved, err := repo.Update(ctx, site.ID, MonitorPatch{URL: &address})
	if err != nil || moved.Domain != "" || !moved.DomainExpiresAt.IsZero() || !moved.CertificateExpiresAt.IsZero() {
		t.Fatalf("site = %+v, error = %v", moved, err)
	}
	if err := repo.StoreDomain(ctx, site, DomainRecord{Name: "example.com", ExpiresAt: ends}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if monitor, _ := repo.Get(ctx, site.ID); monitor.Domain != "" {
		t.Fatal("an answer about the old address must not count")
	}
	if due, err := repo.ClaimDomainLookups(ctx, 10, time.Hour); err != nil || len(due) != 1 || due[0].ID != site.ID {
		t.Fatalf("sites to look up after the move = %+v, error = %v", due, err)
	}

	// A new text makes the last result meaningless.
	site = moved
	check(100)
	text := "Sold out"
	if monitor, err := repo.Update(ctx, site.ID, MonitorPatch{ExpectedText: &text}); err != nil || !monitor.LastCheckedAt.IsZero() || monitor.ExpectedText != text {
		t.Fatalf("site = %+v, error = %v", monitor, err)
	}
}

func TestWarningsWaitForMessages(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	repo := openTestFileRepository(t, dir)
	site, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	soon := CheckRecord{StatusCode: 200, LatencyMS: 100, Success: true, Certificate: SiteCertificate{ExpiresAt: time.Now().Add(100 * time.Hour)}}
	addTestRecord(t, ctx, repo, site, soon, AlertPolicy{})
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelWebhook}, FailureThreshold: 2}
	addTestRecord(t, ctx, repo, site, soon, policy)
	repo.Close()

	repo = openTestFileRepository(t, dir)
	addTestRecord(t, ctx, repo, site, soon, policy)
	events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
	if err != nil || len(events) != 1 || events[0].Payload.EventType != alertEventCertificateExpiring {
		t.Fatalf("one message for messages that came later and a restart: %+v, error = %v", events, err)
	}
}

func TestSitesFromOlderVersionsGetTheUsualLimit(t *testing.T) {
	var site storedMonitor
	if err := site.UnmarshalJSON([]byte(`{"id":"mon_1","url":"https://example.com"}`)); err != nil || site.SlowAfterMS != defaultSlowAfterMS || site.ID != "mon_1" {
		t.Fatalf("site = %+v, error = %v", site, err)
	}
	if err := site.UnmarshalJSON([]byte(`{"id":"mon_1","slow_after_ms":0}`)); err != nil || site.SlowAfterMS != 0 {
		t.Fatalf("a turned off warning came back: %+v, error = %v", site, err)
	}
}

func TestCertificateStep(t *testing.T) {
	now := time.Date(2026, time.December, 27, 12, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		lifetime, left time.Duration
		days           int
		reached        bool
	}{
		"fresh":                       {daysOf(90), daysOf(60), 0, false},
		"should have renewed":         {daysOf(90), daysOf(14), 14, true},
		"between steps":               {daysOf(90), daysOf(5), 7, true},
		"the last day":                {daysOf(90), 10 * time.Hour, 1, true},
		"over":                        {daysOf(90), -time.Hour, 1, true},
		"45 days, just renews itself": {daysOf(45), daysOf(14), 0, false},
		"45 days, late":               {daysOf(45), daysOf(7), 7, true},
		"6 days, usual":               {daysOf(6), daysOf(3), 0, false},
		"6 days, late":                {daysOf(6), 20 * time.Hour, 1, true},
		"nobody knows the start":      {0, daysOf(10), 14, true},
	} {
		certificate := SiteCertificate{ExpiresAt: now.Add(test.left)}
		if test.lifetime > 0 {
			certificate.IssuedAt = certificate.ExpiresAt.Add(-test.lifetime)
		}
		if days, reached := certificateStep(certificate, now); days != test.days || reached != test.reached {
			t.Errorf("%s: step = %d, %t, want %d, %t", name, days, reached, test.days, test.reached)
		}
	}
	if _, reached := (Monitor{}).domainTrouble(now); reached {
		t.Error("an unknown end of a domain is no trouble")
	}
}

func TestExpectedTextValidation(t *testing.T) {
	policy := NewNetworkPolicy(testCheckerConfig(t))
	input := MonitorInput{URL: "http://1.1.1.1/", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200}
	for _, text := range []string{"", "Купити", strings.Repeat("я", maxExpectedTextLength)} {
		input.ExpectedText = text
		if err := validateMonitorInput(input, policy); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
	for _, text := range []string{"two\nlines", "\x00", "\xff", strings.Repeat("я", maxExpectedTextLength+1)} {
		input.ExpectedText = text
		if err := validateMonitorInput(input, policy); !errors.Is(err, ErrInvalidMonitor) {
			t.Errorf("%q: %v", text, err)
		}
	}
	input.ExpectedText = ""
	for limit, allowed := range map[int]bool{0: true, 100: true, 60_000: true, -1: false, 99: false, 60_001: false} {
		input.SlowAfterMS = &limit
		if err := validateMonitorInput(input, policy); (err == nil) != allowed {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
}

func TestCheckerLooksForText(t *testing.T) {
	pages := map[string]struct{ contentType, body string }{
		"/shop":    {"text/html; charset=utf-8", "<html><body><button class=\"buy\">Додати <b>до</b>\n   кошика</button><div>Total</div><div>5&nbsp;&euro;</div></body></html>"},
		"/old":     {"text/html; charset=windows-1251", "<p>\xca\xf3\xef\xe8\xf2\xe8 \xe7\xe0\xf0\xe0\xe7</p>"},
		"/meta":    {"text/html", "<meta charset=\"windows-1251\"><p>\xca\xf3\xef\xe8\xf2\xe8</p>"},
		"/long":    {"text/html", "<p>" + strings.Repeat("Довга сторінка. ", 20_000) + "</p><footer>Кінець</footer>"},
		"/endless": {"text/html", strings.Repeat("Endless page. ", largestPage/14+1) + "Too far"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page := pages[r.URL.Path]
		w.Header().Set("Content-Type", page.contentType)
		_, _ = w.Write([]byte(page.body))
	}))
	defer server.Close()
	checker := NewChecker(server.Client(), testCheckerConfig(t), nil)
	for _, test := range []struct {
		path, text string
		found      bool
	}{
		{"/shop", "додати до кошика", true},
		{"/shop", "ДОДАТИ  до кошика", true},
		{"/shop", "Total 5 €", true},
		{"/shop", `class="buy"`, true},
		{"/shop", "Немає в наявності", false},
		{"/old", "Купити зараз", true},
		{"/old", "Продано", false},
		{"/meta", "купити", true},
		{"/long", "Кінець", true},
		{"/endless", "Endless page", true},
		{"/endless", "Too far", false},
	} {
		result := checker.CheckMonitor(t.Context(), Monitor{ID: "mon_1", URL: server.URL + test.path, ExpectedStatus: 200, ExpectedText: test.text})
		if result.Healthy != test.found || result.StatusCode != http.StatusOK || (result.Error == errExpectedTextMissing) == test.found {
			t.Errorf("%s, %q: result = %+v", test.path, test.text, result)
		}
	}
	record := CheckRecordFromResult(checker.CheckMonitor(t.Context(), Monitor{URL: server.URL + "/shop", ExpectedStatus: 200, ExpectedText: "certificate timeout"}))
	if reason := failureReason(record.Error, record.StatusCode); reason != "Text not found" {
		t.Errorf("reason = %q", reason)
	}
}

func TestCheckerMeetsARobotCheck(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("cf-mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	result := NewChecker(server.Client(), testCheckerConfig(t), nil).CheckMonitor(t.Context(), Monitor{URL: server.URL, ExpectedStatus: 200})
	if result.Healthy || result.StatusCode != http.StatusForbidden || failureReason(result.Error, result.StatusCode) != "Robot check" {
		t.Fatalf("result = %+v", result)
	}
	card := writerIn("en", "", false).alertCard([]AlertPayload{{EventType: alertEventIncidentFailure, URL: "https://example.com/", Error: result.Error, StatusCode: 403, ConsecutiveFailures: 3, AlertNumber: 1}})
	if !strings.Contains(card.text, "Robot check since") || !strings.HasSuffix(card.text, "so visitors can probably still open it.") {
		t.Fatalf("text = %s", card.text)
	}
}

func TestCheckerReadsCertificate(t *testing.T) {
	later, sooner := time.Now().Add(80*24*time.Hour).UTC().Truncate(time.Second), time.Now().Add(9*24*time.Hour).UTC().Truncate(time.Second)
	secure := func(end time.Time) *tls.ConnectionState {
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{{NotBefore: end.Add(-90 * 24 * time.Hour), NotAfter: end}, {NotAfter: end.Add(-time.Hour)}}}
	}
	client := &http.Client{Transport: checkerRoundTripperFunc(func(request *http.Request) (*http.Response, error) {
		response := &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: http.Header{}, Request: request}
		switch request.URL.Host {
		case "example.com":
			response.StatusCode, response.TLS = http.StatusMovedPermanently, secure(sooner)
			response.Header.Set("Location", "https://www.example.com/")
		case "www.example.com":
			response.TLS = secure(later)
		}
		return response, nil
	})}
	checker := NewChecker(client, testCheckerConfig(t), nil)
	for address, want := range map[string]time.Time{
		"https://www.example.com/": later, "https://example.com/": sooner, "http://plain.example/": {},
	} {
		if result := checker.Check(t.Context(), CheckJob{URL: address}); !result.Healthy || !result.Certificate.ExpiresAt.Equal(want) {
			t.Errorf("%s: result = %+v, want the end %s", address, result, want)
		}
	}
}

func TestWarningsShareAMessage(t *testing.T) {
	now := time.Now()
	waiting := []waitingAlert{
		{ID: "one", Payload: AlertPayload{EventType: alertEventCertificateExpiring}, CreatedAt: now.Add(-20 * time.Second)},
		{ID: "two", Payload: AlertPayload{EventType: alertEventCertificateExpiring}, CreatedAt: now},
		{ID: "down", Payload: AlertPayload{EventType: alertEventIncidentFailure, IncidentID: "inc", ConsecutiveFailures: 3}, CreatedAt: now},
	}
	held := alertsToHold(waiting, nil, now)
	if slices.Sort(held); !slices.Equal(held, []string{"one", "two"}) {
		t.Fatalf("held = %v, and an outage must not wait", held)
	}
	if held := alertsToHold(waiting, nil, now.Add(alertGatherTime)); len(held) != 0 {
		t.Fatalf("still held = %v", held)
	}
}

func TestTelegramWarningCards(t *testing.T) {
	now := time.Date(2026, time.December, 27, 14, 0, 0, 0, time.UTC)
	event := func(kind, address string, change func(*AlertPayload)) AlertPayload {
		payload := AlertPayload{EventType: kind, MonitorID: "mon_" + address, URL: "https://" + address + "/", Domain: address, CheckedAt: now}
		change(&payload)
		return payload
	}
	ends := func(left time.Duration) func(*AlertPayload) {
		return func(payload *AlertPayload) { payload.ExpiresAt = now.Add(left) }
	}
	pace := func(latency int64) func(*AlertPayload) {
		return func(payload *AlertPayload) {
			payload.LatencyMS, payload.SlowAfterMS = latency, 3000
			payload.StartedAt, payload.ResolvedAt = now.Add(-40*time.Minute), now
		}
	}
	refused := func(reason string) func(*AlertPayload) {
		return func(payload *AlertPayload) {
			payload.Error, payload.Elsewhere = reason, placesThatSee(true, true, false)
			payload.StartedAt, payload.ResolvedAt = now.Add(-40*time.Minute), now
		}
	}
	const since = `<tg-time unix="1798377600" format="t">13:20 UTC</tg-time>`
	for name, test := range map[string]struct {
		events []AlertPayload
		silent bool
		want   string
	}{
		"certificate": {[]AlertPayload{event(alertEventCertificateExpiring, "a.example", ends(daysOf(14)-time.Minute))}, true,
			"🟡 <b>The certificate of a.example ends in 13 days</b>\nIt is valid until <tg-time unix=\"1799589540\" format=\"D\">10 January 2027</tg-time> and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away."},
		"certificate tomorrow": {[]AlertPayload{event(alertEventCertificateExpiring, "a.example", ends(20*time.Hour))}, false,
			"🟡 <b>The certificate of a.example ends in 20 hours</b>\nIt is valid until <tg-time unix=\"1798452000\" format=\"D\">28 December 2026</tg-time> and should have renewed itself by now, so ask the host why it did not. After that browsers warn visitors away."},
		"domain": {[]AlertPayload{event(alertEventDomainExpiring, "a.example", ends(daysOf(30)))}, true,
			"🟡 <b>The registration of a.example ends in 30 days</b>\nIt is paid until <tg-time unix=\"1800972000\" format=\"D\">26 January 2027</tg-time>. Renew it at the registrar, or the site and its mail stop."},
		"domain is over": {[]AlertPayload{event(alertEventDomainExpiring, "a.example", ends(-time.Hour))}, false,
			"🟠 <b>The registration of a.example is over</b>\nIt ended on <tg-time unix=\"1798376400\" format=\"D\">27 December 2026</tg-time>. Renew it at the registrar now: the site and its mail can stop at any moment."},
		"slow": {[]AlertPayload{event(alertEventResponseSlow, "a.example", pace(4230))}, false,
			"🟡 <b>a.example is slow</b>\nIt usually takes 4.2 s to answer since " + since + ". More than 3 s counts as slow."},
		"fast again": {[]AlertPayload{event(alertEventResponseRecovery, "a.example", pace(640))}, true,
			"🟢 <b>a.example is fast again</b>\nIt was slow for 40 minutes, since " + since + ". Now it answers in 640 ms."},
		"only here": {[]AlertPayload{event(alertEventAccessLost, "a.example", refused("unexpected status 403"))}, false,
			"🟡 <b>Only Site Checker cannot open a.example</b>\nIt works from Kyiv and Berlin, so visitors can use it. Status 403 here since " + since +
				": the host may block the address of Site Checker, or the network between them has a problem. Meanwhile the checks come from other countries."},
		"opens again": {[]AlertPayload{event(alertEventAccessRestored, "a.example", refused(""))}, true,
			"🟢 <b>Site Checker can open a.example again</b>\nIt could not for 40 minutes, since " + since + ". For visitors the site worked all the time."},
		"two refuse only here": {[]AlertPayload{event(alertEventAccessLost, "b.example", refused("context deadline exceeded")), event(alertEventAccessLost, "a.example", refused("unexpected status 403"))}, false,
			"🟡 <b>Only Site Checker cannot open 2 sites</b>\nThey work from other countries, so visitors can use them. If they share a host, it may block the address of Site Checker. " +
				"Meanwhile the checks come from other countries.\n\n<blockquote>a.example: status 403\nb.example: no response</blockquote>"},
		"two certificates": {[]AlertPayload{event(alertEventCertificateExpiring, "b.example", ends(daysOf(7))), event(alertEventCertificateExpiring, "a.example", ends(daysOf(2)))}, false,
			"🟡 <b>2 certificates end soon</b>\nThey should have renewed themselves by now, so ask the host why they did not.\n\n<blockquote>a.example: in 2 days\nb.example: in 7 days</blockquote>"},
		"two domains": {[]AlertPayload{event(alertEventDomainExpiring, "b.example", ends(daysOf(7))), event(alertEventDomainExpiring, "a.example", ends(-time.Hour))}, false,
			"🟡 <b>2 domains need a renewal</b>\nRenew them at the registrar, or the sites and their mail stop.\n\n<blockquote>a.example: already over\nb.example: in 7 days</blockquote>"},
		"two sites are slow": {[]AlertPayload{event(alertEventResponseSlow, "b.example", pace(4000)), event(alertEventResponseSlow, "a.example", pace(5500))}, false,
			"🟡 <b>2 sites are slow</b>\nIf they share a server, start there.\n\n<blockquote>a.example: 5.5 s\nb.example: 4 s</blockquote>"},
	} {
		card := writerIn("en", "https://panel.example", true).alertCard(test.events)
		if card.text != test.want || card.silent != test.silent || card.banner != "" || len(card.actions) != 0 {
			t.Errorf("%s: silent = %t, banner = %q\n got %s\nwant %s", name, card.silent, card.banner, card.text, test.want)
		}
		if len(card.buttons) != 1 || !strings.HasPrefix(card.buttons[0].URL, "https://panel.example") {
			t.Errorf("%s: buttons = %+v", name, card.buttons)
		}
	}
	sameDomain := []AlertPayload{event(alertEventDomainExpiring, "a.example", ends(daysOf(7))), event(alertEventDomainExpiring, "a.example", ends(daysOf(7)))}
	if card := writerIn("en", "", false).alertCard(sameDomain); !strings.Contains(card.text, "The registration of a.example ends in 7 days") {
		t.Errorf("two pages of one domain: %s", card.text)
	}
}
