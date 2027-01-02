package sitechecker

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	testCopyPassword = "a password for tests"
	testPasswordCost = 4
)

func seal(t *testing.T, content []byte) []byte {
	t.Helper()
	var file bytes.Buffer
	sealed, err := newSealedWriter(&file, testCopyPassword, testPasswordCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sealed.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := sealed.Close(); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}

func unseal(file []byte, password string) ([]byte, error) {
	reader, err := newSealedReader(bytes.NewReader(file), password)
	if err != nil {
		return nil, err
	}
	return io.ReadAll(reader)
}

func TestSealedFile(t *testing.T) {
	header := len(sealedMagic) + 1 + sealedSaltSize
	for _, size := range []int{0, 1, sealedBlock - 1, sealedBlock, sealedBlock + 1, 3 * sealedBlock} {
		content := bytes.Repeat([]byte("Aß7"), size/3+1)[:size]
		file := seal(t, content)
		if opened, err := unseal(file, " "+testCopyPassword+"\n"); err != nil || !bytes.Equal(opened, content) {
			t.Fatalf("size %d: %d bytes came back, error = %v", size, len(opened), err)
		}
		if size > 3 && bytes.Contains(file, content[:4]) {
			t.Fatalf("size %d: the content is readable", size)
		}
		if _, err := unseal(file, "another password"); !errors.Is(err, errWrongPassword) {
			t.Fatalf("size %d, wrong password: error = %v", size, err)
		}
		// Whatever is cut off, changed, or added, the file does not open.
		for _, cut := range []int{1, 20, sealedBlock + 16} {
			if len(file)-cut < header {
				continue
			}
			if _, err := unseal(file[:len(file)-cut], testCopyPassword); err == nil {
				t.Fatalf("size %d without the last %d bytes opens", size, cut)
			}
		}
		if _, err := unseal(append(slices.Clone(file), 'x'), testCopyPassword); err == nil {
			t.Fatalf("size %d with one more byte opens", size)
		}
		for _, at := range []int{len(sealedMagic) + 3, header, len(file) - 1} {
			changed := slices.Clone(file)
			changed[at] ^= 1
			if _, err := unseal(changed, testCopyPassword); err == nil {
				t.Fatalf("size %d with a changed byte %d opens", size, at)
			}
		}
	}

	// Two blocks change places.
	file := seal(t, bytes.Repeat([]byte("a"), 3*sealedBlock))
	block := sealedBlock + 16
	swapped := slices.Concat(file[:header], file[header+block:header+2*block], file[header:header+block], file[header+2*block:])
	if _, err := unseal(swapped, testCopyPassword); err == nil {
		t.Fatal("a file with swapped blocks opens")
	}

	greedy := seal(t, nil)
	greedy[len(sealedMagic)] = 30
	for name, file := range map[string][]byte{"empty": {}, "short": []byte("Site"), "a picture": bytes.Repeat([]byte{0x89, 'P', 'N', 'G'}, 100), "asks for all the memory": greedy} {
		if _, err := unseal(file, testCopyPassword); !errors.Is(err, errNotACopy) && !errors.Is(err, errDamagedCopy) {
			t.Fatalf("%s: error = %v", name, err)
		}
	}
}

type testInstallation struct {
	*DataKeeper
	dir string
	cfg Config
}

// openTestInstallation starts the parts of the program that know the data.
func openTestInstallation(t *testing.T, dir string, desktop bool) *testInstallation {
	t.Helper()
	logger := slog.New(slog.DiscardHandler)
	if err := finishImport(dir); err != nil {
		t.Fatal(err)
	}
	repo := openTestFileRepository(t, dir)
	service := NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger)
	settings := filepath.Join(dir, settingsFileName)
	installation := &testInstallation{dir: dir}
	alerts := &AlertSettings{path: settings, apply: func(cfg Config) { installation.cfg = cfg }}
	absences := OpenAbsenceLog(filepath.Join(dir, absenceFileName), repo.Watching(), repo.AbsencesFromChecks, time.Now(), logger)
	service.WatchAbsences(absences)
	policy := NewNetworkPolicy(testCheckerConfig(t))
	installation.DataKeeper = &DataKeeper{
		repo: repo, service: service, absences: absences, alerts: alerts, desktop: desktop, version: "v9.9.9", logger: logger, passwordCost: testPasswordCost,
		heartbeat: NewHeartbeat(settings, policy, http.DefaultClient, "test", repo.ChecksInTime, logger), clients: NewClients(dir, service, repo, logger),
	}
	return installation
}

func (i *testInstallation) add(t *testing.T, url string, checks ...bool) Monitor {
	t.Helper()
	monitor, err := i.repo.Create(t.Context(), MonitorInput{URL: url, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, success := range checks {
		addTestCheck(t, t.Context(), i.repo, monitor, success, 50, AlertPolicy{Enabled: true, Channels: []string{alertChannelTelegram}, FailureThreshold: 2})
	}
	return monitor
}

func (i *testInstallation) copy(t *testing.T) []byte {
	t.Helper()
	var file bytes.Buffer
	if err := i.Write(&file, testCopyPassword, "", time.Now()); err != nil {
		t.Fatal(err)
	}
	return file.Bytes()
}

func (i *testInstallation) sites(t *testing.T) []string {
	t.Helper()
	monitors, _, err := i.repo.List(t.Context(), 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	urls := []string{}
	for _, monitor := range monitors {
		urls = append(urls, strings.TrimPrefix(monitor.URL, "http://1.1.1.1/"))
	}
	slices.Sort(urls)
	return urls
}

func saveSettings(t *testing.T, dir string, settings storedSettings) {
	t.Helper()
	if err := changeSettings(filepath.Join(dir, settingsFileName), func(stored *storedSettings) { *stored = settings }); err != nil {
		t.Fatal(err)
	}
}

func TestDataMovesToAnotherComputer(t *testing.T) {
	ctx := t.Context()
	home := openTestInstallation(t, t.TempDir(), true)
	saveSettings(t, home.dir, storedSettings{Telegram: &storedTelegram{BotToken: testTelegramToken, ChatID: "42"}, KeepAwake: true, IconShown: true})
	shop := home.add(t, "http://1.1.1.1/shop", true, true, false, false)
	home.add(t, "http://1.1.1.1/blog", true)
	file := home.copy(t)
	if bytes.Contains(file, []byte("AAE")) || bytes.Contains(file, []byte("1.1.1.1")) {
		t.Fatal("the copy is readable without the password")
	}

	dir := t.TempDir()
	server := openTestInstallation(t, dir, false)
	old := server.add(t, "http://1.1.1.1/old", true, true, true)
	saveSettings(t, dir, storedSettings{Heartbeat: &storedHeartbeat{URL: "https://hc-ping.com/server"}})
	about, err := server.Import(bytes.NewReader(file), testCopyPassword)
	if err != nil || about.Sites != 2 || about.Program != "v9.9.9" || time.Since(about.CreatedAt) > time.Minute {
		t.Fatalf("about = %+v, error = %v", about, err)
	}

	check := func(server *testInstallation) {
		t.Helper()
		if sites := server.sites(t); !slices.Equal(sites, []string{"blog", "shop"}) {
			t.Fatalf("sites = %v", sites)
		}
		checks, total, err := server.repo.ListChecks(ctx, shop.ID, 0, 10)
		if err != nil || total != 4 || checks[0].Success || !checks[3].Success {
			t.Fatalf("checks = %+v, error = %v", checks, err)
		}
		open, _, err := server.repo.ListIncidents(ctx, incidentStatusOpen, 0, 10)
		if err != nil || len(open) != 1 || open[0].MonitorID != shop.ID {
			t.Fatalf("incidents = %+v, error = %v", open, err)
		}
		settings, err := readSettings(filepath.Join(dir, settingsFileName))
		if err != nil || settings.Telegram == nil || settings.Telegram.ChatID != "42" || settings.KeepAwake || settings.IconShown ||
			settings.Heartbeat == nil || settings.Heartbeat.URL != "https://hc-ping.com/server" {
			t.Fatalf("settings = %+v, error = %v", settings, err)
		}
	}
	check(server)
	if server.cfg.TelegramChatID != "42" {
		t.Fatal("Telegram from the copy is not in use")
	}
	// A message that waited at home would be old news here.
	if events, err := server.repo.ClaimAlerts(ctx, 10, time.Minute, 5); err != nil || len(events) != 0 {
		t.Fatalf("events = %+v, error = %v", events, err)
	}
	if _, err := server.repo.Get(ctx, old.ID); !errors.Is(err, ErrMonitorNotFound) {
		t.Fatalf("the old site: error = %v", err)
	}
	// The checks go on at once and reach the new files.
	jobs, err := server.repo.ClaimDueJobs(ctx, 10, time.Minute, 5)
	if err != nil || len(jobs) == 0 {
		t.Fatalf("jobs = %+v, error = %v", jobs, err)
	}
	blog := slices.IndexFunc(jobs, func(job CheckJobRecord) bool { return job.MonitorID != shop.ID })
	if blog < 0 {
		t.Fatalf("jobs = %+v", jobs)
	}
	lease, err := server.repo.MarkJobProcessing(ctx, jobs[blog].MonitorID, jobs[blog].ID, 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := server.repo.AddCheck(ctx, CheckRecord{MonitorID: lease.MonitorID, JobID: lease.JobID, Success: true, StatusCode: 200, LatencyMS: 77, CheckedAt: time.Now().UTC()}, lease, AlertPolicy{}); err != nil {
		t.Fatal(err)
	}

	// The same after a restart.
	server.repo.Close()
	server = openTestInstallation(t, dir, false)
	check(server)
	if checks, _, err := server.repo.ListChecks(ctx, lease.MonitorID, 0, 10); err != nil || len(checks) != 2 || checks[0].LatencyMS != 77 {
		t.Fatalf("checks after the import = %+v, error = %v", checks, err)
	}

	// What was here before is not lost.
	before := openTestFileRepository(t, filepath.Join(dir, beforeImportFolder))
	if checks, total, err := before.ListChecks(ctx, old.ID, 0, 10); err != nil || total != 3 {
		t.Fatalf("checks from before = %+v, error = %v", checks, err)
	}
	for _, name := range []string{importNewFolder, importReadyFolder} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s stays: %v", name, err)
		}
	}
}

func TestSignalsComeFromOneServer(t *testing.T) {
	server := openTestInstallation(t, t.TempDir(), false)
	saveSettings(t, server.dir, storedSettings{Heartbeat: &storedHeartbeat{URL: "https://hc-ping.com/server"}})
	server.add(t, "http://1.1.1.1/shop", true)
	file := server.copy(t)

	desktop := openTestInstallation(t, t.TempDir(), true)
	if _, err := desktop.Import(bytes.NewReader(file), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if settings, err := readSettings(filepath.Join(desktop.dir, settingsFileName)); err != nil || settings.Heartbeat != nil {
		t.Fatalf("a computer at home would hide that the server is down: %+v, error = %v", settings, err)
	}
	// A new server takes the place of a broken one.
	heir := openTestInstallation(t, t.TempDir(), false)
	if _, err := heir.Import(bytes.NewReader(file), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if status := heir.heartbeat.Status(); status.Service != "hc-ping.com" {
		t.Fatalf("status = %+v", status)
	}
}

func archiveOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var packed bytes.Buffer
	zipped := gzip.NewWriter(&packed)
	archive := tar.NewWriter(zipped)
	for name, content := range files {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(archive, content); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(archive.Close(), zipped.Close()); err != nil {
		t.Fatal(err)
	}
	return seal(t, packed.Bytes())
}

func TestImportRefusesWhatIsNotACopy(t *testing.T) {
	server := openTestInstallation(t, t.TempDir(), false)
	server.add(t, "http://1.1.1.1/mine", true, true)
	good := server.copy(t)
	about, state := `{"format":1}`, `{"version":1,"monitors":[]}`
	for name, attempt := range map[string]struct {
		file     []byte
		password string
		want     error
	}{
		"wrong password":    {good, "not the password", errWrongPassword},
		"half a file":       {good[:len(good)/2], testCopyPassword, nil},
		"not a copy":        {[]byte("PK\x03\x04 some archive that is long enough to have a header"), testCopyPassword, errNotACopy},
		"no archive inside": {seal(t, []byte("hello")), testCopyPassword, errDamagedCopy},
		"nothing inside":    {archiveOf(t, nil), testCopyPassword, errDamagedCopy},
		"no sites":          {archiveOf(t, map[string]string{copyAboutName: about}), testCopyPassword, errDamagedCopy},
		"broken sites":      {archiveOf(t, map[string]string{copyAboutName: about, stateFileName: `{"version":1,"mon`}), testCopyPassword, errDamagedCopy},
		"broken settings":   {archiveOf(t, map[string]string{copyAboutName: about, stateFileName: state, settingsFileName: `{`}), testCopyPassword, errDamagedCopy},
		"newer copy":        {archiveOf(t, map[string]string{copyAboutName: `{"format":2}`, stateFileName: state}), testCopyPassword, errNewerCopy},
		"newer sites":       {archiveOf(t, map[string]string{copyAboutName: about, stateFileName: `{"version":99}`}), testCopyPassword, errNewerCopy},
	} {
		if _, err := server.Import(bytes.NewReader(attempt.file), attempt.password); err == nil || attempt.want != nil && !errors.Is(err, attempt.want) {
			t.Fatalf("%s: error = %v, want %v", name, err, attempt.want)
		}
		if sites := server.sites(t); !slices.Equal(sites, []string{"mine"}) {
			t.Fatalf("%s: sites = %v", name, sites)
		}
	}
	// Names that lead out of the folder are left alone.
	outside := filepath.Join(server.dir, "..", "outside.jsonl")
	if _, err := server.Import(bytes.NewReader(archiveOf(t, map[string]string{
		copyAboutName: about, stateFileName: state, "../outside.jsonl": "x", "checks/../../outside.jsonl": "x", "site-checker.lock": "x",
	})), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(outside); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a file landed outside the folder: %v", err)
	}
	if sites := server.sites(t); len(sites) != 0 {
		t.Fatalf("sites = %v", sites)
	}
}

// A power cut may come between any two steps. The next start goes on.
func TestImportSurvivesPowerCut(t *testing.T) {
	home := openTestInstallation(t, t.TempDir(), false)
	shop := home.add(t, "http://1.1.1.1/new", true, false)
	archive := func(dir string) {
		if err := os.MkdirAll(filepath.Join(dir, reportsFolder), 0o700); err != nil {
			t.Fatal(err)
		}
		for name, content := range map[string]string{filepath.Join(reportsFolder, "2026-11.json"): "{}", clientsFileName: `{"format":1,"clients":[]}`, workFileName: `{"format":1,"notes":[]}`} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	archive(home.dir)
	file := home.copy(t)

	prepare := func() (string, []string) {
		dir := t.TempDir()
		server := openTestInstallation(t, dir, false)
		server.add(t, "http://1.1.1.1/old", true, true, true)
		server.repo.Close()
		archive(dir)
		openTestFileRepository(t, dir).Close() // makes the spare list
		staging := filepath.Join(dir, importNewFolder)
		if _, err := unpackCopy(bytes.NewReader(file), testCopyPassword, staging); err != nil {
			t.Fatal(err)
		}
		if _, err := server.stage(staging); err != nil {
			t.Fatal(err)
		}
		if err := server.mergeSettings(staging); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(staging, filepath.Join(dir, importReadyFolder)); err != nil {
			t.Fatal(err)
		}
		steps := []string{}
		for _, name := range importedNames {
			if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
				steps = append(steps, filepath.Join(dir, name), filepath.Join(dir, beforeImportFolder, name))
			}
			if name != stateBackupFileName {
				steps = append(steps, filepath.Join(dir, importReadyFolder, name), filepath.Join(dir, name))
			}
		}
		return dir, steps
	}
	_, steps := prepare()
	for done := 0; done <= len(steps); done += 2 {
		dir, steps := prepare()
		if err := os.MkdirAll(filepath.Join(dir, beforeImportFolder), 0o700); err != nil {
			t.Fatal(err)
		}
		for step := 0; step < done; step += 2 {
			if err := os.Rename(steps[step], steps[step+1]); err != nil {
				t.Fatal(err)
			}
		}
		server := openTestInstallation(t, dir, false)
		checks, _, err := server.repo.ListChecks(t.Context(), shop.ID, 0, 10)
		if sites := server.sites(t); !slices.Equal(sites, []string{"new"}) || err != nil || len(checks) != 2 {
			t.Fatalf("after %d steps: sites = %v, checks = %d, error = %v", done/2, sites, len(checks), err)
		}
		if sites := (&testInstallation{DataKeeper: &DataKeeper{repo: openTestFileRepository(t, filepath.Join(dir, beforeImportFolder))}}).sites(t); !slices.Equal(sites, []string{"old"}) {
			t.Fatalf("after %d steps: sites from before = %v", done/2, sites)
		}

		// If the program cannot finish while it runs, everything goes back.
		dir, steps = prepare()
		if err := os.MkdirAll(filepath.Join(dir, beforeImportFolder), 0o700); err != nil {
			t.Fatal(err)
		}
		for step := 0; step < done; step += 2 {
			if err := os.Rename(steps[step], steps[step+1]); err != nil {
				t.Fatal(err)
			}
		}
		if err := undoImport(dir, importedNames); err != nil {
			t.Fatal(err)
		}
		server = openTestInstallation(t, dir, false)
		if sites := server.sites(t); !slices.Equal(sites, []string{"old"}) {
			t.Fatalf("undone after %d steps: sites = %v", done/2, sites)
		}
		if absences, err := filepath.Glob(filepath.Join(dir, checksFolder, "*")); err != nil || len(absences) != 1 {
			t.Fatalf("undone after %d steps: history = %v, error = %v", done/2, absences, err)
		}
	}
}

func TestDailyCopies(t *testing.T) {
	ctx := t.Context()
	server := openTestInstallation(t, t.TempDir(), false)
	cleanConfigEnv(t)
	t.Setenv("HTTPS_ADDR", ":9443")
	if _, err := LoadConfig(); err != nil {
		t.Fatal(err)
	}
	settings := serverSettingsInUse()
	if !strings.Contains(settings, "HTTPS_ADDR=:9443\n") || strings.Contains(settings, "API_KEY") {
		t.Fatalf("settings = %q", settings)
	}
	var told []string
	copies := NewDailyCopies(server.dir, testCopyPassword, settings, server.DataKeeper, func(_ context.Context, text string) error {
		told = append(told, text)
		return nil
	}, slog.New(slog.DiscardHandler))
	folder := filepath.Join(server.dir, copiesFolder)
	noon := time.Date(2026, time.December, 27, 12, 0, 0, 0, time.Local)

	copies.look(ctx, noon)
	if status := copies.Status(); status.Count != 0 || status.LastAt != nil {
		t.Fatalf("an empty installation has a copy: %+v", status)
	}
	server.add(t, "http://1.1.1.1/shop", true, true)
	copies.look(ctx, noon)
	copies.look(ctx, noon.Add(time.Hour))
	first := filepath.Join(folder, "site-checker-2026-12-27.sitechecker")
	if status := copies.Status(); status.Count != 1 || status.LastAt == nil || status.Error != "" {
		t.Fatalf("status = %+v", status)
	}
	file, err := os.Open(first)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	opened := t.TempDir()
	if about, err := unpackCopy(file, testCopyPassword, opened); err != nil || about.Sites != 1 {
		t.Fatalf("about = %+v, error = %v", about, err)
	}
	if content, err := os.ReadFile(filepath.Join(opened, serverCopyName)); err != nil || string(content) != settings {
		t.Fatalf("server settings = %q, error = %v", content, err)
	}

	for day := range 120 {
		copies.look(ctx, noon.AddDate(0, 0, day))
	}
	if days := copies.days(); len(days) != keptDailyCopies+keptMonths || days[0] != "2027-04-25" || days[13] != "2027-04-12" ||
		!slices.Equal(days[14:], []string{"2027-04-01", "2027-03-01", "2027-02-01"}) {
		t.Fatalf("days = %v", days)
	}
	if left, err := os.ReadDir(folder); err != nil || len(left) != len(copies.days()) {
		t.Fatalf("other files stay in the folder: %v, error = %v", left, err)
	}

	// Trouble is told once a day and does not touch the older copies.
	history := filepath.Join(server.dir, checksFolder)
	if err := os.Rename(history, history+".away"); err != nil {
		t.Fatal(err)
	}
	broken := noon.AddDate(0, 0, 120)
	copies.look(ctx, broken)
	copies.look(ctx, broken.Add(time.Hour))
	if status := copies.Status(); len(told) != 1 || status.Error == "" || status.Count != len(copies.days()) {
		t.Fatalf("told = %v, status = %+v", told, status)
	}
	if err := os.Rename(history+".away", history); err != nil {
		t.Fatal(err)
	}
	copies.look(ctx, broken.Add(2*time.Hour))
	if status := copies.Status(); status.Error != "" || copies.days()[0] != "2027-04-26" {
		t.Fatalf("status = %+v", status)
	}
}

func TestForgottenDays(t *testing.T) {
	days := []string{}
	for day := range 100 {
		days = append(days, testNoon.AddDate(0, 0, -day).Format(time.DateOnly))
	}
	kept := []string{}
	gone := forgottenDays(days)
	for _, day := range days {
		if !slices.Contains(gone, day) {
			kept = append(kept, day)
		}
	}
	want := append(slices.Clone(days[:14]), "2026-12-01", "2026-11-01", "2026-10-01")
	if !slices.Equal(kept, want) {
		t.Fatalf("kept = %v, want %v", kept, want)
	}
	if gone := forgottenDays(nil); len(gone) != 0 {
		t.Fatalf("gone = %v", gone)
	}
}

func TestCopiesInThePanel(t *testing.T) {
	const key = "a-key-for-the-panel-in-tests"
	server, handler := newPanelTestServer(t, key)
	withKey := func(r *http.Request) { r.Header.Set("X-API-Key", key) }
	form := func(file []byte, password string) (string, func(*http.Request)) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		_ = writer.WriteField("password", password)
		part, err := writer.CreateFormFile("file", "copy.sitechecker")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(file)
		_ = writer.Close()
		return body.String(), func(r *http.Request) {
			withKey(r)
			r.Header.Set("Content-Type", writer.FormDataContentType())
		}
	}
	answer := func(method, path, body string, edit func(*http.Request)) (int, string) {
		t.Helper()
		resp := panelRequest(t, server, method, path, body, edit)
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(content)
	}
	export := `{"password":"` + testCopyPassword + `"}`
	if status, _ := answer(http.MethodPost, "/api/v1/data/export", export, withKey); status != http.StatusConflict {
		t.Fatalf("an installation without files: status = %d", status)
	}
	if status, body := answer(http.MethodGet, "/api/v1/settings", "", withKey); status != http.StatusOK || strings.Contains(body, "copies") || strings.Contains(body, "heartbeat") {
		t.Fatalf("status = %d, body = %s", status, body)
	}

	installation := openTestInstallation(t, t.TempDir(), false)
	installation.add(t, "http://1.1.1.1/shop", true)
	handler.SetDataKeeper(installation.DataKeeper, NewDailyCopies(installation.dir, testCopyPassword, "", installation.DataKeeper, nil, handler.logger))
	handler.SetHeartbeat(installation.heartbeat)
	if status, _ := answer(http.MethodPost, "/api/v1/data/export", export, nil); status != http.StatusUnauthorized {
		t.Fatalf("without a key: status = %d", status)
	}
	if status, body := answer(http.MethodPost, "/api/v1/data/export", `{"password":"  short "}`, withKey); status != http.StatusUnprocessableEntity || !strings.Contains(body, "weak_password") {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	resp := panelRequest(t, server, http.MethodPost, "/api/v1/data/export", export, withKey)
	file, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK || !strings.HasSuffix(resp.Header.Get("Content-Disposition"), `.sitechecker"`) {
		t.Fatalf("status = %d, headers = %v, error = %v", resp.StatusCode, resp.Header, err)
	}

	installation.add(t, "http://1.1.1.1/later")
	body, edit := form(file, "not the password")
	if status, answer := answer(http.MethodPost, "/api/v1/data/import", body, edit); status != http.StatusUnprocessableEntity || !strings.Contains(answer, "wrong_password") {
		t.Fatalf("status = %d, body = %s", status, answer)
	}
	if status, answer := answer(http.MethodPost, "/api/v1/data/import", "hello", withKey); status != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", status, answer)
	}
	if sites := installation.sites(t); len(sites) != 2 {
		t.Fatalf("sites = %v", sites)
	}
	body, edit = form(file, testCopyPassword)
	status, text := answer(http.MethodPost, "/api/v1/data/import", body, edit)
	var about CopyAbout
	if err := json.Unmarshal([]byte(text), &about); err != nil || status != http.StatusOK || about.Sites != 1 {
		t.Fatalf("status = %d, body = %s, error = %v", status, text, err)
	}
	if sites := installation.sites(t); !slices.Equal(sites, []string{"shop"}) {
		t.Fatalf("sites = %v", sites)
	}
	if status, body := answer(http.MethodGet, "/api/v1/settings", "", withKey); status != http.StatusOK || !strings.Contains(body, `"copies":{"daily":{"count":0}}`) {
		t.Fatalf("status = %d, body = %s", status, body)
	}
}
