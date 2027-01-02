package sitechecker

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type clientsTest struct {
	*Clients
	repo *FileMonitorRepository
	dir  string
}

func newClientsTest(t *testing.T) *clientsTest {
	t.Helper()
	dir := t.TempDir()
	repo := openTestFileRepository(t, dir)
	return &clientsTest{Clients: openTestClients(dir, repo), repo: repo, dir: dir}
}

func openTestClients(dir string, repo *FileMonitorRepository) *Clients {
	logger := slog.New(slog.DiscardHandler)
	return NewClients(dir, NewMonitorService(repo, nil, NewMetrics("test", "test", "test", 0), AlertPolicy{}, logger), repo, logger)
}

func (c *clientsTest) site(t *testing.T, url string) string {
	t.Helper()
	monitor, err := c.repo.Create(t.Context(), MonitorInput{URL: url, IntervalSeconds: 60, TimeoutSeconds: 5, ExpectedStatus: 200})
	if err != nil {
		t.Fatal(err)
	}
	return monitor.ID
}

func (c *clientsTest) save(t *testing.T, id string, input ClientInput) Client {
	t.Helper()
	client, err := c.Save(t.Context(), id, input)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func (c *clientsTest) monitor(t *testing.T, id string) Monitor {
	t.Helper()
	monitor, err := c.repo.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return monitor
}

func TestClientsShareTheirSites(t *testing.T) {
	clients := newClientsTest(t)
	shop, blog, cafe := clients.site(t, "http://1.1.1.1/shop"), clients.site(t, "http://1.1.1.1/blog"), clients.site(t, "http://1.1.1.1/cafe")

	tea := clients.save(t, "", ClientInput{Name: "  Demo   Shop ", Language: "uk", SiteIDs: []string{shop, blog, shop}, Send: true, IntervalSeconds: 300})
	if tea.Name != "Demo Shop" || !slices.Equal(tea.SiteIDs, []string{shop, blog}) || !strings.HasPrefix(tea.ID, "cli_") || tea.CreatedAt.IsZero() {
		t.Fatalf("client = %+v", tea)
	}
	for _, id := range []string{shop, blog} {
		if site := clients.monitor(t, id); site.ClientLanguage != "uk" || site.IntervalSeconds != 300 {
			t.Fatalf("site = %+v", site)
		}
	}
	if site := clients.monitor(t, cafe); site.ClientLanguage != "" || site.IntervalSeconds != 60 {
		t.Fatalf("another site changed too: %+v", site)
	}

	// A site has one client, so the second client takes it from the first.
	alps := clients.save(t, "", ClientInput{Name: "Alps", Language: "de", SiteIDs: []string{blog, cafe}, Without: []string{"speed", "speed"}})
	if owner, found := clients.Of(blog); !found || owner.ID != alps.ID || !slices.Equal(owner.Without, []string{"speed"}) {
		t.Fatalf("owner = %+v", owner)
	}
	if first, _ := clients.Get(tea.ID); !slices.Equal(first.SiteIDs, []string{shop}) {
		t.Fatalf("first client = %+v", first)
	}
	if site := clients.monitor(t, blog); site.ClientLanguage != "de" || site.IntervalSeconds != 300 {
		t.Fatalf("site = %+v", site)
	}

	// Somebody chooses another language for one site, in the panel or in the bot.
	french, italian := "en", ""
	for _, language := range []*string{&french, &italian} {
		if _, err := clients.service.Update(t.Context(), cafe, MonitorPatch{ClientLanguage: language}); err != nil {
			t.Fatal(err)
		}
		if owner, _ := clients.Get(alps.ID); owner.Language != *language || clients.monitor(t, blog).ClientLanguage != *language || clients.monitor(t, shop).ClientLanguage != "uk" {
			t.Fatalf("client = %+v, blog = %+v", owner, clients.monitor(t, blog))
		}
	}

	// A new start reads the same list. Clients are in the order of their names.
	again := openTestClients(clients.dir, clients.repo)
	if list := again.List(); len(list) != 2 || list[0].Name != "Alps" || list[1].Name != "Demo Shop" || !list[1].Send || list[0].Send {
		t.Fatalf("clients = %+v", list)
	}
	// A deleted site is gone from the client, and a deleted client leaves the sites.
	if err := clients.repo.Delete(t.Context(), cafe); err != nil {
		t.Fatal(err)
	}
	if owner, _ := clients.Get(alps.ID); !slices.Equal(owner.SiteIDs, []string{blog}) {
		t.Fatalf("client = %+v", owner)
	}
	if err := clients.Delete(alps.ID); err != nil {
		t.Fatal(err)
	}
	if _, found := clients.Of(blog); found || clients.monitor(t, blog).IntervalSeconds != 300 {
		t.Fatal("the site still has a client, or changed")
	}
	if err := clients.Delete(alps.ID); !errors.Is(err, errNoClient) {
		t.Fatalf("error = %v", err)
	}
}

func TestClientsRefuse(t *testing.T) {
	clients := newClientsTest(t)
	clients.save(t, "", ClientInput{Name: "Demo Shop"})
	for name, attempt := range map[string]struct {
		id    string
		input ClientInput
		want  error
	}{
		"no name":            {"", ClientInput{Name: "  "}, errClientName},
		"a long name":        {"", ClientInput{Name: strings.Repeat("я", longestReportName+1)}, errClientName},
		"the same name":      {"", ClientInput{Name: "demo shop"}, errClientExists},
		"an unknown client":  {"cli_1", ClientInput{Name: "Alps"}, errNoClient},
		"an unknown site":    {"", ClientInput{Name: "Alps", SiteIDs: []string{"mon_1"}}, errClientSites},
		"an unknown word":    {"", ClientInput{Name: "Alps", Language: "fr"}, errInvalidLanguage},
		"an unknown part":    {"", ClientInput{Name: "Alps", Without: []string{"uptime"}}, errClientParts},
		"checks too often":   {"", ClientInput{Name: "Alps", IntervalSeconds: 10}, errClientInterval},
		"checks once a week": {"", ClientInput{Name: "Alps", IntervalSeconds: 7 * 86400}, errClientInterval},
	} {
		if _, err := clients.Save(t.Context(), attempt.id, attempt.input); !errors.Is(err, attempt.want) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	var undrawable *errUndrawable
	if _, err := clients.Save(t.Context(), "", ClientInput{Name: "茶"}); !errors.As(err, &undrawable) {
		t.Errorf("error = %v", err)
	}
	if list := clients.List(); len(list) != 1 {
		t.Fatalf("clients = %+v", list)
	}

	// The program does not write over a list that it cannot read.
	file := filepath.Join(clients.dir, clientsFileName)
	for _, content := range []string{"{", `{"format":2,"clients":[]}`} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		damaged := openTestClients(clients.dir, clients.repo)
		if _, err := damaged.Save(t.Context(), "", ClientInput{Name: "Alps"}); !errors.Is(err, errClientsUnreadable) {
			t.Fatalf("error = %v", err)
		}
		if kept, err := os.ReadFile(file); err != nil || string(kept) != content {
			t.Fatalf("file = %s, error = %v", kept, err)
		}
	}
}

func TestClientsAPI(t *testing.T) {
	server, handler := newPanelTestServer(t, "")
	request := func(method, path, body string) (int, string) {
		resp := panelRequest(t, server, method, "/api/v1/clients"+path, body, nil)
		content, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(content)
	}
	if status, body := request(http.MethodGet, "", ""); status != http.StatusConflict || !strings.Contains(body, "clients_unsupported") {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	clients := newClientsTest(t)
	site := clients.site(t, "http://1.1.1.1/shop")
	handler.SetClients(clients.Clients)
	if status, body := request(http.MethodGet, "", ""); status != http.StatusOK || strings.TrimSpace(body) != `{"items":[]}` {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	status, body := request(http.MethodPost, "", `{"name":"Demo Shop","language":"uk","site_ids":["`+site+`"],"send":true,"without":["days"]}`)
	var client Client
	if err := json.Unmarshal([]byte(body), &client); status != http.StatusCreated || err != nil || client.Name != "Demo Shop" || !slices.Equal(client.SiteIDs, []string{site}) {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	if status, body := request(http.MethodPut, "/"+client.ID, `{"name":"Tea","send":false}`); status != http.StatusOK || !strings.Contains(body, `"site_ids":[]`) || !strings.Contains(body, `"without":[]`) {
		t.Fatalf("status = %d, body = %s", status, body)
	}
	for _, attempt := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodPost, "", `{"name":"TEA"}`, http.StatusConflict, "client_exists"},
		{http.MethodPost, "", `{"name":""}`, http.StatusUnprocessableEntity, "invalid_name"},
		{http.MethodPost, "", `{"name":"茶"}`, http.StatusUnprocessableEntity, "invalid_name"},
		{http.MethodPost, "", `{"name":"Alps","language":"fr"}`, http.StatusUnprocessableEntity, "invalid_client"},
		{http.MethodPost, "", `{"title":"Alps"}`, http.StatusBadRequest, "invalid_json"},
		{http.MethodPut, "/cli_1", `{"name":"Alps"}`, http.StatusNotFound, "client_not_found"},
		{http.MethodDelete, "/cli_1", "", http.StatusNotFound, "client_not_found"},
		{http.MethodDelete, "/" + client.ID, "", http.StatusNoContent, ""},
	} {
		if status, body := request(attempt.method, attempt.path, attempt.body); status != attempt.status || !strings.Contains(body, attempt.code) {
			t.Errorf("%s %s %s: status = %d, body = %s", attempt.method, attempt.path, attempt.body, status, body)
		}
	}
	locked, handler := newPanelTestServer(t, "key")
	handler.SetClients(clients.Clients)
	if resp := panelRequest(t, locked, http.MethodGet, "/api/v1/clients", "", nil); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestClientsGetOneReport(t *testing.T) {
	test := newReportTest(t)
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, test.zone), time.Date(2027, 1, 1, 0, 0, 0, 0, test.zone)
	site := func(name string) string {
		return test.site(t, "http://1.1.1.1/"+name, month, month, next, 10*time.Minute, steady(300)).ID
	}
	alone, blog, cafe, shop, silent := site("alone"), site("blog"), site("cafe"), site("shop"), site("silent")
	clients := &clientsTest{Clients: test.clients, repo: test.repo, dir: test.dir}
	tea := clients.save(t, "", ClientInput{Name: "Demo Shop", Language: "uk", SiteIDs: []string{shop, blog, cafe}, Send: true, Without: []string{"speed"}})
	hidden := clients.save(t, "", ClientInput{Name: "Silent", Language: "de", SiteIDs: []string{silent}})
	reports := test.open()
	if err := reports.Choose(ReportsChoice{Send: true, Language: "en", Signed: true}); err != nil {
		t.Fatal(err)
	}
	reports.look(t.Context(), next.Add(reportsHour*time.Hour))
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage", "1.1.1.1-alone-2026-12.pdf", "Demo-Shop-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
	if text := test.posts[0].caption; !strings.Contains(text, "Here are 2 reports.") {
		t.Fatalf("announcement = %q", text)
	}
	if caption := test.posts[2].caption; caption != "Звіт про сайти: Demo Shop, грудень 2026\n\nУсі ваші сайти працювали без збоїв.\n\n1.1.1.1/blog: доступність 100%\n1.1.1.1/cafe: доступність 100%\n1.1.1.1/shop: доступність 100%" {
		t.Fatalf("caption = %q", caption)
	}
	checkPDF(t, test.posts[2].content)
	if pages := bytes.Count(test.posts[2].content, []byte("/Type /Page ")); pages != 4 {
		t.Fatalf("pages = %d", pages)
	}
	text := textOfPDF(t, test.posts[2].content)
	for _, want := range []string{"Demo Shop", "1.1.1.1/blog", "1.1.1.1/cafe", "1.1.1.1/shop", "1 / 4", "4 / 4", "Загальний час простою"} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not have %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "Середній час відповіді") || strings.Contains(text, "швидко") {
		t.Errorf("the report talks about the speed:\n%s", text)
	}

	// Nothing goes out twice, and a client that wants the report again gets it.
	reports.look(t.Context(), next.Add(12*time.Hour))
	if sent := test.sent(); len(sent) != 3 {
		t.Fatalf("sent = %v", sent)
	}
	clients.save(t, hidden.ID, ClientInput{Name: "Silent", Language: "de", SiteIDs: []string{silent}, Send: true})
	reports.look(t.Context(), next.Add(13*time.Hour))
	if sent := test.sent(); len(sent) != 4 || sent[3] != "1.1.1.1-silent-2026-12.pdf" || !strings.HasPrefix(test.posts[3].caption, "Website-Bericht") {
		t.Fatalf("sent = %v", sent)
	}

	// The month that is not over yet has a name of its own.
	if present, err := reports.Report("current", tea.ID, "", next.Add(-time.Hour)); err != nil || present.Name != "Demo-Shop-2026-12.pdf" {
		t.Fatalf("report = %s, error = %v", present.Name, err)
	}

	// One site of a client is there on its own as well.
	single, err := reports.Report("2026-12", cafe, "", next)
	if err != nil || single.Name != "1.1.1.1-cafe-2026-12.pdf" || !strings.HasPrefix(single.Caption, "Звіт про сайт: ") || strings.Contains(single.Caption, "мс") {
		t.Fatalf("report = %s, %q, error = %v", single.Name, single.Caption, err)
	}
	// An old report follows the clients of today, except for a deleted site.
	if err := test.repo.Delete(t.Context(), shop); err != nil {
		t.Fatal(err)
	}
	clients.save(t, tea.ID, ClientInput{Name: "Tea", Language: "ru", SiteIDs: []string{blog, alone}, Send: true})
	report, err := reports.Report("2026-12", tea.ID, "", next)
	if err != nil || report.Name != "Tea-2026-12.pdf" || !slices.Equal(report.Sites, []string{alone, blog, shop}) || !strings.HasPrefix(report.Caption, "Отчёт о сайтах: Tea, декабрь 2026") {
		t.Fatalf("report = %s, %q, sites = %v, error = %v", report.Name, report.Caption, report.Sites, err)
	}
	status, err := reports.Status(next.Add(time.Hour))
	if err != nil || len(status.Months) != 1 {
		t.Fatalf("status = %+v, error = %v", status, err)
	}
	owners := map[string]string{}
	for _, site := range status.Months[0].Sites {
		owners[site.ID] = site.ClientID
	}
	if owners[shop] != tea.ID || owners[alone] != tea.ID || owners[cafe] != "" || owners[silent] != hidden.ID {
		t.Fatalf("owners = %v", owners)
	}
	if err := clients.Delete(tea.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reports.Report("2026-12", tea.ID, "", next); !errors.Is(err, errNoReport) {
		t.Fatalf("error = %v", err)
	}
}

// Somebody stops the report of a client while the files are on their way.
func TestClientReportIsStoppedOnTheWay(t *testing.T) {
	test := newReportTest(t)
	month, next := time.Date(2026, 12, 1, 0, 0, 0, 0, test.zone), time.Date(2027, 1, 1, 0, 0, 0, 0, test.zone)
	clients := &clientsTest{Clients: test.clients, repo: test.repo, dir: test.dir}
	var second Client
	for _, name := range []string{"a", "b", "c"} {
		site := test.site(t, "http://1.1.1.1/"+name, month, month, next, time.Hour, steady(300))
		client := clients.save(t, "", ClientInput{Name: "Client " + name, SiteIDs: []string{site.ID}, Send: true})
		if name == "b" {
			second = client
		}
	}
	reports := test.open()
	if err := reports.Choose(ReportsChoice{Send: true, Language: "en"}); err != nil {
		t.Fatal(err)
	}
	test.refuse = func(post reportPost) int {
		if post.file == "1.1.1.1-a-2026-12.pdf" {
			clients.save(t, second.ID, ClientInput{Name: second.Name, SiteIDs: second.SiteIDs})
		}
		return 0
	}
	reports.look(t.Context(), next.Add(reportsHour*time.Hour))
	if sent := test.sent(); !slices.Equal(sent, []string{"sendMessage", "1.1.1.1-a-2026-12.pdf", "1.1.1.1-c-2026-12.pdf"}) {
		t.Fatalf("sent = %v", sent)
	}
}

func TestReportOfManySites(t *testing.T) {
	zone := kyiv(t)
	quiet, fell, slow := sampleMonth(zone, 0), sampleMonth(zone, 1), sampleMonth(zone, 0)
	fell.ID, fell.URL, slow.ID, slow.URL, slow.AverageMS = "b", "https://blog.example.com/", "c", "https://www.a-slow-one.example.com/", 1429
	third := slow
	third.URL = "https://third.example.com/"
	part := quiet
	part.Covered = 0.5
	silent := quiet
	silent.Failed, silent.AverageMS, silent.SlowestMS = silent.Checks, 0, 0
	for name, attempt := range map[string]struct {
		sites   []SiteMonth
		without []string
		wants   map[string][]string
		avoids  []string
	}{
		"quiet": {[]SiteMonth{quiet, quiet}, nil, map[string][]string{
			"en": {"All of your sites stayed up", "89,280 checks and not one failure. Every site also answered fast.", "Average answer"},
			"uk": {"Усі ваші сайти працювали без", "89 280 перевірок і жодної невдалої. Усі сайти відповідали швидко.", "Простій"},
			"ru": {"Все ваши сайты работали", "89 280 проверок и ни одной неудачной. Все сайты отвечали быстро.", "Простой"},
			"de": {"Alle Ihre Websites waren", "89.280 Prüfungen und kein einziger Fehler. Alle Websites haben auch schnell", "Ausfallzeit"},
			"pl": {"Wszystkie Państwa strony działały", "89 280 kontroli, ani jednej nieudanej. Do tego wszystkie strony odpowiadały", "Przestój"},
		}, nil},
		"one fell, one is slow": {[]SiteMonth{quiet, fell, slow}, nil, map[string][]string{
			"en": {"1 of your 3 sites went down", "blog.example.com was down for 4 minutes. It happened on 1 December at 17:44.", "An orange bar is a day with an outage."},
			"uk": {"Збої були на 1 із 3 ваших сайтів", "blog.example.com не працював 4 хвилини. Це сталося 1 грудня о 17:44."},
			"ru": {"Сбои были на 1 из 3 ваших сайтов", "blog.example.com не работал 4 минуты. Это случилось 1 декабря в 17:44."},
			"de": {"Eine Ihrer 3 Websites ist", "blog.example.com war 4 Minuten nicht erreichbar. Das war am 1. Dezember um"},
			"pl": {"Jedna z 3 Państwa stron miała", "Strona blog.example.com nie działała przez 4 minuty. Stało się to 1 grudnia o"},
		}, nil},
		"all fell": {[]SiteMonth{fell, sampleMonth(zone, 2)}, nil, map[string][]string{
			"en": {"Every one of your sites went down", "3 outages. The longest one, on shop.test, lasted 11 minutes and began on 3"},
			"uk": {"Збої були на кожному вашому"},
			"ru": {"Сбои были на каждом вашем"},
			"de": {"Jede Ihrer Websites ist ausgefallen"},
			"pl": {"Każda z Państwa stron miała awarię"},
		}, nil},
		"two are slow": {[]SiteMonth{part, slow, third}, nil, map[string][]string{
			"en": {"There were no outages during the", "133,920 checks and not one failure. These sites answer slowly, and that is worth fixing:"},
		}, nil},
		"nothing but the numbers": {[]SiteMonth{fell, slow, silent}, reportParts, map[string][]string{
			"en": {"1 of your 3 sites went down", "Total downtime"},
		}, []string{"Average answer", "Day by day", "slowly", "17:44–17:48", "Longest answer"}},
	} {
		for code, wants := range attempt.wants {
			file := monthlyReport(clientReport{Client: "Demo Shop", Without: attempt.without, Sites: attempt.sites}, languageOf(code), ReportLook{Signed: true}, zone)
			checkPDF(t, file)
			text := textOfPDF(t, file)
			lines := strings.Split(text, "\n")
			for _, want := range append(wants, "Demo Shop", "1 / "+string(rune('1'+len(attempt.sites)))) {
				if !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
					t.Errorf("%s in %s has no line %q:\n%s", name, code, want, text)
				}
			}
			for _, avoid := range attempt.avoids {
				if strings.Contains(text, avoid) {
					t.Errorf("%s in %s says %q", name, code, avoid)
				}
			}
		}
	}

	// The list goes on on another page, and the caption stays short enough.
	sites := make([]SiteMonth, 60)
	for index := range sites {
		sites[index] = fell
	}
	report := clientReport{Client: strings.Repeat("Щ", longestReportName), Sites: sites}
	for _, language := range clientLanguages {
		file := monthlyReport(report, language, ReportLook{}, zone)
		checkPDF(t, file)
		if text := textOfPDF(t, file); strings.Count(text, language.report().columns[2]+"\n") < 3 {
			t.Errorf("%s: the list is on one page", language.Code)
		}
		if caption := language.caption(report, zone); len([]rune(caption)) > 1024 || !strings.HasSuffix(caption, "…") {
			t.Errorf("%s: caption = %q", language.Code, caption)
		}
	}
}

func TestClientsMoveWithTheData(t *testing.T) {
	home := openTestInstallation(t, t.TempDir(), false)
	site := home.add(t, "http://1.1.1.1/shop", true)
	client, err := home.clients.Save(t.Context(), "", ClientInput{Name: "Demo Shop", SiteIDs: []string{site.ID}, Send: true})
	if err != nil {
		t.Fatal(err)
	}
	file := home.copy(t)
	heir := openTestInstallation(t, t.TempDir(), true)
	if _, err := heir.clients.Save(t.Context(), "", ClientInput{Name: "Old"}); err != nil {
		t.Fatal(err)
	}
	if _, err := heir.Import(bytes.NewReader(file), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if list := heir.clients.List(); len(list) != 1 || list[0].ID != client.ID || !slices.Equal(list[0].SiteIDs, []string{site.ID}) {
		t.Fatalf("clients = %+v", list)
	}
	// A copy from before the clients leaves them alone, also if it fails.
	old := openTestInstallation(t, t.TempDir(), false)
	old.add(t, "http://1.1.1.1/old", true)
	before := old.copy(t)
	if _, err := home.Import(bytes.NewReader(before), testCopyPassword); err != nil {
		t.Fatal(err)
	}
	if list := home.clients.List(); len(list) != 1 || len(list[0].SiteIDs) != 0 {
		t.Fatalf("clients = %+v", list)
	}
	if err := os.RemoveAll(filepath.Join(home.dir, beforeImportFolder)); err != nil {
		t.Fatal(err)
	}
	staging := filepath.Join(home.dir, importReadyFolder)
	if _, err := unpackCopy(bytes.NewReader(before), testCopyPassword, staging); err != nil {
		t.Fatal(err)
	}
	brought := importedNamesIn(staging)
	if slices.Contains(brought, clientsFileName) || !slices.Contains(brought, stateFileName) {
		t.Fatalf("names = %v", brought)
	}
	if err := undoImport(home.dir, brought); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home.dir, clientsFileName)); err != nil {
		t.Fatal(err)
	}
}
