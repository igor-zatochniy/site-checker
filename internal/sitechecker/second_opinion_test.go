package sitechecker

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

type fakePlaces struct {
	answers []PlaceAnswer
	err     error
	asked   int
}

func (f *fakePlaces) Ask(context.Context, string, int, time.Duration) ([]PlaceAnswer, error) {
	f.asked++
	return f.answers, f.err
}

func placesThatSee(states ...bool) []PlaceAnswer {
	cities := []PlaceAnswer{{City: "Kyiv", Country: "UA"}, {City: "Berlin", Country: "DE"}, {City: "Warsaw", Country: "PL"}}
	answers := make([]PlaceAnswer, len(states))
	for index, fine := range states {
		answers[index] = cities[index]
		if answers[index].OK = fine; fine {
			answers[index].StatusCode, answers[index].LatencyMS = 200, int64(100*(index+1))
		} else {
			answers[index].Error = "timeout"
		}
	}
	return answers
}

func TestSecondOpinion(t *testing.T) {
	monitor := Monitor{ID: "mon_1", URL: "https://example.com/", TimeoutSeconds: 5, ExpectedStatus: 200}
	timeout := CheckResult{MonitorID: monitor.ID, URL: monitor.URL, Error: "context deadline exceeded"}
	const threshold, plenty = 3, 2 * time.Minute
	places := &fakePlaces{}
	opinion := NewSecondOpinion(places, discardLogger())
	again := timeout
	repeated := 0
	weigh := func(result CheckResult) CheckResult {
		return opinion.weigh(t.Context(), monitor, result, threshold, plenty, func(context.Context) CheckResult { repeated++; return again })
	}
	older := func(by time.Duration) {
		memory := opinion.sites[monitor.ID]
		memory.askedAt = memory.askedAt.Add(-by)
		opinion.sites[monitor.ID] = memory
	}
	expect := func(when string, result CheckResult, healthy bool, asked int) {
		t.Helper()
		if result.Healthy != healthy || result.Elsewhere != healthy || places.asked != asked {
			t.Fatalf("%s: result = %+v, asked %d times, want %d", when, result, places.asked, asked)
		}
	}

	// Down everywhere: the first failure asks, and so does the one that makes a
	// message, so that the message is fresh.
	places.answers = placesThatSee(false, false, false)
	first := weigh(timeout)
	expect("first failure", first, false, 1)
	if len(first.Places) != 3 {
		t.Fatalf("places = %+v", first.Places)
	}
	if second := weigh(timeout); second.Places != nil {
		t.Fatalf("an old answer must not look new: %+v", second)
	}
	expect("second failure", timeout, false, 1)
	expect("third failure", weigh(timeout), false, 2)
	expect("fourth failure", weigh(timeout), false, 2)
	older(downEverywhereAge)
	expect("a long outage", weigh(timeout), false, 3)
	if repeated != 0 {
		t.Fatal("a site that is down everywhere needs no second look")
	}

	// It is back for the others, but not for us.
	places.answers = placesThatSee(true, false, true)
	older(downEverywhereAge)
	seen := weigh(timeout)
	expect("only here", seen, true, 4)
	if seen.StatusCode != 200 || seen.Duration != 300*time.Millisecond || seen.ErrorHere != timeout.Error || seen.Error != "" || repeated != 1 {
		t.Fatalf("result = %+v", seen)
	}
	expect("a minute later", weigh(timeout), true, 4)
	places.err = errors.New("no answer")
	older(onlyHereAge)
	expect("the others are silent", weigh(timeout), true, 5)
	older(onlyHereLongest)
	expect("the others are silent for long", weigh(timeout), false, 6)

	// A glitch that is over when the others look counts as before.
	places.err, again = nil, CheckResult{Healthy: true, StatusCode: 200}
	expect("a glitch", weigh(timeout), false, 7)
	expect("fine again", CheckResult{}, false, 7)
	weigh(CheckResult{Healthy: true})
	if len(opinion.sites) != 0 {
		t.Fatal("a healthy site needs no memory")
	}

	// Nobody is asked about these.
	for name, result := range map[string]CheckResult{"missing text": {Error: errExpectedTextMissing, StatusCode: 200}, "healthy": {Healthy: true}} {
		if got := weigh(result); got.Error != result.Error || got.Elsewhere || places.asked != 7 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	monitor.URL = "http://192.168.1.1/"
	expect("private address", weigh(timeout), false, 7)
	monitor.URL = "https://example.com/"
	if got := opinion.weigh(t.Context(), monitor, timeout, threshold, 50*time.Second, nil); got.Healthy || places.asked != 7 {
		t.Error("there is no time left before the lease ends")
	}
	for range secondOpinionsAtOnce {
		opinion.slots <- struct{}{}
	}
	expect("too many questions at once", weigh(timeout), false, 7)
	var none *SecondOpinion
	if got := none.weigh(t.Context(), monitor, timeout, threshold, plenty, nil); got.Error != timeout.Error {
		t.Error("without other places nothing changes")
	}
}

// A robot check in front of a site turns volunteers away, no matter whether
// the site works.
func TestRefusedPlacesDecideNothing(t *testing.T) {
	refused := PlaceAnswer{City: "Dnipro", Country: "UA", StatusCode: 403, Error: errRobotCheck, Refused: true}
	firewall := PlaceAnswer{City: "Lodz", Country: "PL", StatusCode: 403, Error: "unexpected status 403", Refused: true}
	fine := placesThatSee(true, true, true)
	monitor := Monitor{ID: "mon_1", URL: "https://example.com/", TimeoutSeconds: 5, ExpectedStatus: 200}
	for name, test := range map[string]struct {
		here    CheckResult
		answers []PlaceAnswer
		healthy bool
		places  int
	}{
		"all turned away":              {CheckResult{Error: "timeout"}, []PlaceAnswer{refused, refused, firewall}, false, 0},
		"one turned away":              {CheckResult{Error: "timeout"}, []PlaceAnswer{refused, fine[1], fine[2]}, true, 2},
		"the same firewall everywhere": {CheckResult{Error: "unexpected status 403", StatusCode: 403}, []PlaceAnswer{firewall, firewall, firewall}, false, 3},
		"a robot check everywhere":     {CheckResult{Error: errRobotCheck, StatusCode: 403}, []PlaceAnswer{refused, refused, refused}, false, 0},
	} {
		places := &fakePlaces{answers: test.answers}
		opinion := NewSecondOpinion(places, discardLogger())
		weigh := func() CheckResult {
			return opinion.weigh(t.Context(), monitor, test.here, 3, 2*time.Minute, func(context.Context) CheckResult { return test.here })
		}
		if result := weigh(); result.Healthy != test.healthy || len(result.Places) != test.places {
			t.Errorf("%s: result = %+v", name, result)
		}
		if weigh(); places.asked != 1 {
			t.Errorf("%s: asked %d times in a minute", name, places.asked)
		}
	}
}

func TestVerdictOfPlaces(t *testing.T) {
	for _, test := range []struct {
		states []bool
		want   placeVerdict
	}{
		{nil, placesUnknown}, {[]bool{true}, placesDown}, {[]bool{false}, placesDown}, {[]bool{true, false}, placesDown}, {[]bool{true, true}, placesFine},
		{[]bool{true, true, false}, placesFine}, {[]bool{true, false, false}, placesDown},
	} {
		if got := verdictOf(placesThatSee(test.states...)); got != test.want {
			t.Errorf("%v: verdict = %d, want %d", test.states, got, test.want)
		}
	}
}

func TestInMemoryOnlyHere(t *testing.T) {
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	assertOnlyHere(t, t.Context(), repo, repo.store.ageOnlyHere)
}

func TestFileOnlyHere(t *testing.T) {
	repo := openTestFileRepository(t, t.TempDir())
	assertOnlyHere(t, t.Context(), repo, repo.store.ageOnlyHere)
}

func (s *MonitorStore) ageOnlyHere(by time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, monitor := range s.byID {
		if !monitor.OnlyHereSince.IsZero() {
			monitor.OnlyHereSince = monitor.OnlyHereSince.Add(-by)
			s.byID[id] = monitor
		}
	}
}

// assertOnlyHere follows a site that refuses only this program. Every storage
// tells the same story.
func assertOnlyHere(t *testing.T, ctx context.Context, repo watchTestRepository, age func(time.Duration)) {
	t.Helper()
	policy := AlertPolicy{Enabled: true, Channels: []string{alertChannelWebhook}, FailureThreshold: 2}
	site, err := repo.Create(ctx, MonitorInput{URL: "http://1.1.1.1/here", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	get := func() Monitor {
		t.Helper()
		monitor, err := repo.Get(ctx, site.ID)
		if err != nil {
			t.Fatal(err)
		}
		return monitor
	}
	heard := func(events ...string) []AlertPayload {
		t.Helper()
		claimed, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
		if err != nil || len(claimed) != len(events) {
			t.Fatalf("messages = %+v, error = %v, want %v", claimed, err, events)
		}
		payloads := make([]AlertPayload, len(claimed))
		for index, event := range claimed {
			if payloads[index] = event.Payload; event.Payload.EventType != events[index] {
				t.Fatalf("messages = %+v, want %v", claimed, events)
			}
			if err := repo.MarkAlertDelivered(ctx, event.ID, event.LeaseToken); err != nil {
				t.Fatal(err)
			}
		}
		return payloads
	}
	fine := SiteCertificate{IssuedAt: time.Now().Add(-time.Hour).Truncate(time.Second), ExpiresAt: time.Now().Add(2000 * time.Hour).Truncate(time.Second)}
	addTestRecord(t, ctx, repo, site, CheckRecord{StatusCode: 200, LatencyMS: 50, Success: true, Certificate: fine}, policy)

	elsewhere := CheckRecord{StatusCode: 200, LatencyMS: 9000, Success: true, Elsewhere: true, ErrorHere: "unexpected status 403", Places: placesThatSee(true, true, false)}
	for range 4 {
		addTestRecord(t, ctx, repo, site, elsewhere, policy)
	}
	monitor := get()
	if monitor.OnlyHereSince.IsZero() || monitor.OnlyHereError != "unexpected status 403" || !monitor.CertificateExpiresAt.Equal(fine.ExpiresAt) {
		t.Fatalf("site = %+v", monitor)
	}
	heard()
	checks, _, err := repo.ListChecks(ctx, site.ID, 0, 10)
	if err != nil || len(checks) != 5 || !checks[0].Elsewhere || !checks[0].Success || checks[4].Elsewhere {
		t.Fatalf("checks = %+v, error = %v", checks, err)
	}
	age(6 * time.Minute)
	addTestRecord(t, ctx, repo, site, elsewhere, policy)
	lost := heard(alertEventAccessLost)[0]
	if lost.Error != "unexpected status 403" || len(lost.Elsewhere) != 3 || lost.StartedAt.IsZero() {
		t.Fatalf("message = %+v", lost)
	}
	addTestRecord(t, ctx, repo, site, elsewhere, policy)
	heard()
	addTestCheck(t, ctx, repo, site, true, 40, policy)
	if restored := heard(alertEventAccessRestored)[0]; restored.ResolvedAt.Sub(restored.StartedAt) < 6*time.Minute {
		t.Fatalf("message = %+v", restored)
	}
	if monitor := get(); !monitor.OnlyHereSince.IsZero() || monitor.OnlyHereError != "" {
		t.Fatalf("site = %+v", monitor)
	}

	// Later the site goes down for everybody, and the message says so.
	addTestRecord(t, ctx, repo, site, elsewhere, policy)
	age(20 * time.Minute)
	addTestRecord(t, ctx, repo, site, elsewhere, policy)
	heard(alertEventAccessLost)
	down := CheckRecord{Error: "timeout", Places: placesThatSee(false, false, false)}
	addTestRecord(t, ctx, repo, site, down, policy)
	addTestRecord(t, ctx, repo, site, CheckRecord{Error: "timeout"}, policy)
	if failure := heard(alertEventIncidentFailure)[0]; len(failure.Elsewhere) != 3 || failure.Elsewhere[0] != down.Places[0] {
		t.Fatalf("message = %+v", failure)
	}
	incidents, _, err := repo.ListIncidents(ctx, incidentStatusOpen, 0, 10)
	if err != nil || len(incidents) != 1 || len(incidents[0].Elsewhere) != 3 {
		t.Fatalf("incidents = %+v, error = %v", incidents, err)
	}
	addTestCheck(t, ctx, repo, site, true, 40, policy)
	heard(alertEventIncidentRecovery)

	// A pause forgets who could open the site.
	addTestRecord(t, ctx, repo, site, elsewhere, policy)
	off := false
	if monitor, err := repo.Update(ctx, site.ID, MonitorPatch{Enabled: &off}); err != nil || !monitor.OnlyHereSince.IsZero() || monitor.OnlyHereError != "" {
		t.Fatalf("site = %+v, error = %v", monitor, err)
	}
}

func TestOutageMessageNamesOtherPlaces(t *testing.T) {
	now := time.Now()
	for want, places := range map[string][]PlaceAnswer{
		"\nIt is the same from Kyiv, Berlin, and Warsaw.":       placesThatSee(false, false, false),
		"\nIt works from Kyiv, but not from Berlin and Warsaw.": placesThatSee(true, false, false),
		"checks in a row.": nil,
	} {
		payload := AlertPayload{EventType: alertEventIncidentFailure, URL: "https://example.com/", Error: "timeout", ConsecutiveFailures: 3, AlertNumber: 1, StartedAt: now, CheckedAt: now, Elsewhere: places}
		if card := writerIn("en", "", false).alertCard([]AlertPayload{payload}); !strings.HasSuffix(card.text, want) {
			t.Errorf("text = %q, want %q", card.text, want)
		}
		payload.AlertNumber = 2
		if card := writerIn("en", "", false).alertCard([]AlertPayload{payload}); !strings.HasSuffix(card.text, "checks in a row.") {
			t.Errorf("a reminder repeats old news: %q", card.text)
		}
	}
}

// TestWorkerAsksOtherPlaces runs whole checks of a site that refuses only this
// program.
func TestWorkerAsksOtherPlaces(t *testing.T) {
	ctx := t.Context()
	client := &http.Client{Transport: checkerRoundTripperFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	})}
	cfg := testCheckerConfig(t)
	cfg.AllowedPorts = map[int]struct{}{443: {}}
	metrics := NewMetrics("test", "commit", "date", 0)
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(cfg))
	service := NewMonitorService(repo, NewChecker(client, cfg, metrics), metrics, AlertPolicy{Enabled: true, Channels: []string{alertChannelWebhook}, FailureThreshold: 2}, discardLogger())
	fine := place("Kyiv", "UA", answered(200, 120)) + "," + place("Berlin", "DE", answered(200, 80))
	broken := place("Kyiv", "UA", failedWith("timeout", "target")) + "," + place("Berlin", "DE", failedWith("timeout", "target"))
	fake := &fakeGlobalping{results: []string{fine, broken, broken}}
	opinion := NewSecondOpinion(startFakeGlobalping(t, fake), discardLogger())
	service.AskOtherPlaces(opinion)
	monitor, err := service.Create(ctx, MonitorInput{URL: "https://example.com", IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	check := func() CheckRecord {
		t.Helper()
		job, _, err := repo.CreateManualJob(ctx, monitor.ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := service.ClaimDueJobs(ctx, 1, time.Minute, defaultMaxJobAttempts); err != nil {
			t.Fatal(err)
		}
		delivery := QueueDelivery{Job: CheckJobMessage{JobID: job.ID, MonitorID: monitor.ID, Attempt: 1}, Ack: func(context.Context) error { return nil }}
		if err := handleQueueDelivery(ctx, 1, service, delivery, 2*time.Minute, discardLogger()); err != nil {
			t.Fatal(err)
		}
		records, _, err := repo.ListChecks(ctx, monitor.ID, 0, 1)
		if err != nil || len(records) != 1 {
			t.Fatalf("records = %+v, error = %v", records, err)
		}
		return records[0]
	}
	if record := check(); !record.Success || !record.Elsewhere || record.LatencyMS != 120 || record.StatusCode != 200 {
		t.Fatalf("record = %+v", record)
	}
	memory := opinion.sites[monitor.ID]
	memory.askedAt = time.Time{}
	opinion.sites[monitor.ID] = memory
	if record := check(); record.Success || record.Elsewhere || record.Error != "connection refused" {
		t.Fatalf("record = %+v", record)
	}
	check()
	events, err := repo.ClaimAlerts(ctx, 10, time.Minute, 5)
	if err != nil || len(events) != 1 || len(events[0].Payload.Elsewhere) != 2 || events[0].Payload.ConsecutiveFailures != 2 {
		t.Fatalf("messages = %+v, error = %v", events, err)
	}
}
