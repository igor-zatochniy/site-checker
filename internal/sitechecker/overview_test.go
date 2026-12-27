package sitechecker

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func TestInMemoryOverviewRepository(t *testing.T) {
	repo := NewInMemoryMonitorRepository(NewNetworkPolicy(testCheckerConfig(t)))
	assertOverviewRepository(t, t.Context(), repo)
}

type overviewTestRepository interface {
	MonitorRepository
	OverviewRepository
}

// assertOverviewRepository describes what every storage backend must return.
func assertOverviewRepository(t *testing.T, ctx context.Context, repo overviewTestRepository) {
	t.Helper()
	start := time.Now().UTC().Add(-time.Minute)
	create := func(rawURL string) Monitor {
		t.Helper()
		monitor, err := repo.Create(ctx, MonitorInput{URL: rawURL, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
		if err != nil {
			t.Fatal(err)
		}
		return monitor
	}
	check := func(monitor Monitor, success bool, latency int64) {
		t.Helper()
		addTestCheck(t, ctx, repo, monitor, success, latency, AlertPolicy{})
	}

	failing := create("http://1.1.1.1/failing")
	check(failing, true, 100)
	check(failing, true, 300)
	check(failing, false, 5000)
	check(failing, false, 5000)
	recovered := create("http://1.1.1.1/recovered")
	check(recovered, false, 10)
	check(recovered, true, 50)
	unchecked := create("http://1.1.1.1/unchecked")

	items, total, err := repo.Overview(ctx, start, 3, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 || len(items) != 3 || items[0].Monitor.ID != failing.ID || items[2].Monitor.ID != unchecked.ID {
		t.Fatalf("overview returned %d of %d monitors", len(items), total)
	}
	assertPeriodStats(t, "failing", items[0].Stats, PeriodStats{ChecksTotal: 4, FailedChecks: 2, UptimePercent: 50, AverageLatencyMS: 200})
	assertPeriodStats(t, "unchecked", items[2].Stats, PeriodStats{})
	recent := items[0].RecentChecks
	if len(recent) != 3 || recent[0].LatencyMS != 300 || recent[2].Success || recent[2].StatusCode != 503 {
		t.Fatalf("recent checks must be the latest three, oldest first: %+v", recent)
	}
	if items[0].OpenIncident == nil || items[0].OpenIncident.FailureCount != 2 {
		t.Fatalf("open incident = %+v", items[0].OpenIncident)
	}
	if items[1].OpenIncident != nil || items[2].RecentChecks == nil {
		t.Fatalf("recovered = %+v, unchecked recent checks = %v", items[1].OpenIncident, items[2].RecentChecks)
	}
	if page, total, err := repo.Overview(ctx, start, 3, 1, 1); err != nil || total != 3 || len(page) != 1 || page[0].Monitor.ID != recovered.ID {
		t.Fatalf("second page = %+v, total = %d, error = %v", page, total, err)
	}
	if later, _, err := repo.Overview(ctx, time.Now().UTC().Add(time.Minute), 3, 0, 10); err != nil || later[0].Stats.ChecksTotal != 0 || len(later[0].RecentChecks) != 3 {
		t.Fatalf("a later window must drop the statistics and keep the recent checks: %+v, %v", later, err)
	}

	incidents, total, err := repo.MonitorIncidents(ctx, recovered.ID, 0, 10)
	if err != nil || total != 1 || len(incidents) != 1 || incidents[0].Status != incidentStatusResolved {
		t.Fatalf("incidents = %+v, total = %d, error = %v", incidents, total, err)
	}
	if _, _, err := repo.MonitorIncidents(ctx, "mon_missing", 0, 10); !errors.Is(err, ErrMonitorNotFound) {
		t.Fatalf("incidents of a missing monitor: error = %v", err)
	}

	end := time.Now().UTC().Add(time.Minute)
	reports, err := repo.Report(ctx, ReportQuery{From: start, To: end, Buckets: 4})
	if err != nil {
		t.Fatal(err)
	}
	if len(reports) != 3 || len(reports[0].Buckets) != 4 || len(reports[0].Incidents) != 1 || reports[2].Incidents == nil {
		t.Fatalf("report = %+v", reports)
	}
	assertPeriodStats(t, "report", reports[0].Stats, items[0].Stats)
	var counted int
	for _, bucket := range reports[0].Buckets {
		counted += bucket.ChecksTotal
	}
	if counted != 4 {
		t.Fatalf("buckets hold %d checks, want 4", counted)
	}
	selected, err := repo.Report(ctx, ReportQuery{From: start, To: end, Buckets: 1, MonitorIDs: []string{recovered.ID}})
	if err != nil || len(selected) != 1 || selected[0].Monitor.ID != recovered.ID {
		t.Fatalf("selected report = %+v, error = %v", selected, err)
	}
	past, err := repo.Report(ctx, ReportQuery{From: start.Add(-time.Hour), To: start, Buckets: 2})
	if err != nil || past[0].Stats.ChecksTotal != 0 || len(past[0].Incidents) != 0 {
		t.Fatalf("a past report must be empty: %+v, error = %v", past, err)
	}
}

// addTestCheck moves one check through the same job states as a real one.
func addTestCheck(t *testing.T, ctx context.Context, repo MonitorRepository, monitor Monitor, success bool, latency int64, policy AlertPolicy) {
	t.Helper()
	record := CheckRecord{StatusCode: 200, LatencyMS: latency, Success: success}
	if !success {
		record.StatusCode, record.Error = 503, "unexpected status 503"
	}
	addTestRecord(t, ctx, repo, monitor, record, policy)
}

func addTestRecord(t *testing.T, ctx context.Context, repo MonitorRepository, monitor Monitor, record CheckRecord, policy AlertPolicy) {
	t.Helper()
	job, _, err := repo.CreateManualJob(ctx, monitor.ID)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimDueJobs(ctx, 10, time.Minute, 3)
	if err != nil {
		t.Fatal(err)
	}
	for _, claim := range claimed {
		if err := repo.MarkJobPublished(ctx, claim.PublicationClaim()); err != nil {
			t.Fatal(err)
		}
	}
	lease, err := repo.MarkJobProcessing(ctx, monitor.ID, job.ID, job.Attempt+1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// The clock of Windows moves in steps, and real checks never share a moment.
	for last := time.Now().UnixMicro(); time.Now().UnixMicro() == last; {
		time.Sleep(time.Millisecond)
	}
	record.ID, record.JobID, record.MonitorID, record.CheckedAt = newID("check"), job.ID, monitor.ID, time.Now().UTC()
	if _, err := repo.AddCheck(ctx, record, lease, policy); err != nil {
		t.Fatal(err)
	}
}

func assertPeriodStats(t *testing.T, name string, got, want PeriodStats) {
	t.Helper()
	if got.ChecksTotal != want.ChecksTotal || got.FailedChecks != want.FailedChecks ||
		math.Abs(got.UptimePercent-want.UptimePercent) > 0.001 || math.Abs(got.AverageLatencyMS-want.AverageLatencyMS) > 0.001 {
		t.Fatalf("%s stats = %+v, want %+v", name, got, want)
	}
}

func TestParseReportQuery(t *testing.T) {
	now := time.Date(2026, time.December, 25, 9, 0, 0, 0, time.UTC)
	query, err := parseReportQuery(url.Values{}, now)
	if err != nil || !query.To.Equal(now) || query.To.Sub(query.From) != defaultReportWindow || query.Buckets != defaultReportBuckets {
		t.Fatalf("default query = %+v, error = %v", query, err)
	}
	for name, values := range map[string]url.Values{
		"bad from":     {"from": {"yesterday"}},
		"bad to":       {"to": {"2026-12-25"}},
		"reversed":     {"from": {"2026-12-25T00:00:00Z"}, "to": {"2026-12-24T00:00:00Z"}},
		"too long":     {"from": {"2026-01-01T00:00:00Z"}},
		"no buckets":   {"buckets": {"0"}},
		"many buckets": {"buckets": {"121"}},
	} {
		if _, err := parseReportQuery(values, now); err == nil {
			t.Errorf("%s: query is accepted", name)
		}
	}
}

func TestOverviewEndpointsReturnLists(t *testing.T) {
	server, _ := newPanelTestServer(t, "")
	for _, route := range []string{"/api/v1/overview", "/api/v1/report"} {
		var response struct {
			Items []any `json:"items"`
		}
		resp := panelRequest(t, server, http.MethodGet, route, "", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status = %d", route, resp.StatusCode)
		}
		if decodeResponse(t, resp, &response); response.Items == nil {
			t.Errorf("GET %s: items must be an empty list, not null", route)
		}
	}
	for route, want := range map[string]int{
		"/api/v1/overview?limit=0":         http.StatusBadRequest,
		"/api/v1/report?buckets=x":         http.StatusBadRequest,
		"/api/v1/monitors/mon_x/incidents": http.StatusNotFound,
	} {
		if resp := panelRequest(t, server, http.MethodGet, route, "", nil); resp.StatusCode != want {
			t.Errorf("GET %s: status = %d, want %d", route, resp.StatusCode, want)
		}
	}
}
