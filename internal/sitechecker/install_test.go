package sitechecker

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type practiceServer struct {
	*serverInstaller
	said    *strings.Builder
	steps   []string
	active  bool
	taken   map[int]bool
	noReply map[string]bool
}

func newPracticeServer(t *testing.T) *practiceServer {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "run", "systemd", "system"), 0o755); err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), "site-checker-linux-amd64")
	if err := os.WriteFile(program, []byte("the program"), 0o755); err != nil {
		t.Fatal(err)
	}
	practice := &practiceServer{said: &strings.Builder{}, taken: map[int]bool{}, noReply: map[string]bool{}}
	practice.serverInstaller = &serverInstaller{
		version: "v1.2.3",
		out:     practice.said,
		root:    root,
		program: func() (string, error) { return program, nil },
		isRoot:  func() bool { return true },
		run: func(name string, args ...string) error {
			step := strings.Join(append([]string{name}, args...), " ")
			if strings.Contains(step, "is-active") {
				if practice.active {
					return nil
				}
				return errors.New("inactive")
			}
			practice.steps = append(practice.steps, step)
			practice.active = strings.Contains(step, "restart") || practice.active && !strings.Contains(step, "disable")
			return nil
		},
		reach: func(address string, _ time.Duration) error {
			if practice.noReply[address] {
				return errors.New("no reply")
			}
			return nil
		},
		freePort: func(port int) bool { return !practice.taken[port] },
	}
	return practice
}

func (p *practiceServer) file(t *testing.T, name string) string {
	t.Helper()
	content, err := os.ReadFile(p.path(name))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestInstallSetsUpAServer(t *testing.T) {
	server := newPracticeServer(t)
	if err := server.install(installChoice{domain: "checks.example.com"}); err != nil {
		t.Fatal(err)
	}
	if got := server.file(t, serverProgramPath); got != "the program" {
		t.Errorf("program = %q", got)
	}
	settings, err := server.readSettings()
	if err != nil {
		t.Fatal(err)
	}
	password := settings.get("API_KEY")
	if len(password) < 24 || !strings.Contains(server.said.String(), password) {
		t.Errorf("password %q is not shown in:\n%s", password, server.said)
	}
	if got := strings.Join(server.steps, ", "); got != "systemctl daemon-reload, systemctl enable site-checker, systemctl restart site-checker" {
		t.Errorf("steps = %s", got)
	}
	if !strings.Contains(server.said.String(), "https://checks.example.com") {
		t.Errorf("the address is missing in:\n%s", server.said)
	}

	// The program accepts the settings that the command wrote.
	cleanConfigEnv(t)
	for line := range strings.Lines(string(settings)) {
		if name, value := settingOf(line); name != "" {
			t.Setenv(name, value)
		}
	}
	cfg, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HTTPSDomain != "checks.example.com" || cfg.PanelURL != "https://checks.example.com" || cfg.HealthAddr != "127.0.0.1:8080" {
		t.Errorf("domain = %s, panel = %s, address = %s", cfg.HTTPSDomain, cfg.PanelURL, cfg.HealthAddr)
	}
}

func TestInstallAgainKeepsSettings(t *testing.T) {
	server := newPracticeServer(t)
	if err := server.install(installChoice{domain: "checks.example.com", port: 9000}); err != nil {
		t.Fatal(err)
	}
	first, _ := server.readSettings()
	first += "# mine\nPANEL_CONTACT_NAME=\"Studio One\"\n"
	server.taken = map[int]bool{80: true, 443: true, 9000: true} // by the program itself

	for name, test := range map[string]struct {
		choice installChoice
		domain string
		panel  string
	}{
		"an update":        {installChoice{}, "checks.example.com", "https://checks.example.com"},
		"another domain":   {installChoice{domain: "new.example.com"}, "new.example.com", "https://new.example.com"},
		"behind a website": {installChoice{domain: "new.example.com", behindProxy: true}, "", "https://new.example.com"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := server.write(serverSettingsPath, string(first), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := server.install(test.choice); err != nil {
				t.Fatal(err)
			}
			again, _ := server.readSettings()
			if again.get("API_KEY") != first.get("API_KEY") || again.port() != 9000 || !strings.Contains(string(again), "# mine\nPANEL_CONTACT_NAME=\"Studio One\"\n") {
				t.Errorf("settings changed: %v", again)
			}
			if again.get("HTTPS_DOMAIN") != test.domain || again.get("PANEL_URL") != test.panel {
				t.Errorf("domain = %q, panel = %q", again.get("HTTPS_DOMAIN"), again.get("PANEL_URL"))
			}
		})
	}
	if !strings.Contains(server.said.String(), "updated to 1.2.3") {
		t.Errorf("no word about the update in:\n%s", server.said)
	}
}

// A VPN often keeps the port 443. The panel then lives on a port of its own.
func TestInstallNextToAVPN(t *testing.T) {
	server := newPracticeServer(t)
	server.taken[443] = true
	expect := func(address, panel string) {
		t.Helper()
		settings, err := server.readSettings()
		if err != nil || settings.get("HTTPS_ADDR") != address || settings.get("PANEL_URL") != panel || settings.get("HTTPS_DOMAIN") != "checks.example.com" {
			t.Fatalf("settings = %s, error = %v", settings, err)
		}
	}
	reached := ""
	server.reach = func(address string, _ time.Duration) error {
		reached = address
		return nil
	}
	if err := server.install(installChoice{domain: "checks.example.com", httpsPort: 9443}); err != nil {
		t.Fatal(err)
	}
	expect(":9443", "https://checks.example.com:9443")
	if reached != "https://checks.example.com:9443/healthz" || !strings.Contains(server.said.String(), "https://checks.example.com:9443\n") {
		t.Fatalf("asked %s and said:\n%s", reached, server.said)
	}

	// An update keeps the port and does not stumble over the VPN, even while the
	// service is stopped.
	server.taken[9443], server.taken[80] = true, true
	for _, choice := range []installChoice{{}, {domain: "checks.example.com"}} {
		if err := server.install(choice); err != nil {
			t.Fatal(err)
		}
		expect(":9443", "https://checks.example.com:9443")
	}
	server.active, server.taken = false, map[int]bool{443: true}
	if err := server.install(installChoice{}); err != nil {
		t.Fatal(err)
	}
	server.active, server.taken = false, map[int]bool{443: true, 9443: true}
	if err := server.install(installChoice{}); err == nil || !strings.Contains(err.Error(), "--https-port 9444") {
		t.Fatalf("error = %v", err)
	}

	// The VPN is gone, and the usual port is free.
	server.taken = map[int]bool{}
	if err := server.install(installChoice{httpsPort: 443}); err != nil {
		t.Fatal(err)
	}
	expect("", "https://checks.example.com")
}

func TestInstallExplainsWhatIsInTheWay(t *testing.T) {
	for name, test := range map[string]struct {
		prepare func(*practiceServer)
		choice  installChoice
		want    string
	}{
		"not the administrator": {func(s *practiceServer) { s.isRoot = func() bool { return false } }, installChoice{}, "sudo"},
		"no systemd":            {func(s *practiceServer) { _ = os.RemoveAll(s.path("/run/systemd")) }, installChoice{}, "Docker"},
		"a web server":          {func(s *practiceServer) { s.taken[443] = true }, installChoice{domain: "checks.example.com"}, "--behind-proxy"},
		"a VPN":                 {func(s *practiceServer) { s.taken[443] = true }, installChoice{domain: "checks.example.com"}, "--https-port 8443"},
		"a port taken by others": {func(s *practiceServer) {
			_ = s.install(installChoice{})
			s.taken[9000] = true
		}, installChoice{port: 9000}, "--port 9001"},
		"a used port":      {func(s *practiceServer) { s.taken[8080] = true }, installChoice{}, "--port 8081"},
		"a broken program": {func(s *practiceServer) { s.noReply["http://127.0.0.1:8080/healthz"] = true }, installChoice{}, "journalctl"},
	} {
		t.Run(name, func(t *testing.T) {
			server := newPracticeServer(t)
			test.prepare(server)
			err := server.install(test.choice)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want it to mention %q", err, test.want)
			}
		})
	}

	server := newPracticeServer(t)
	server.noReply["https://checks.example.com/healthz"] = true
	if err := server.install(installChoice{domain: "checks.example.com"}); err != nil {
		t.Fatalf("a domain that is not ready must not undo the installation: %v", err)
	}
	if !strings.Contains(server.said.String(), "not open from the internet yet") {
		t.Errorf("no hint about the domain in:\n%s", server.said)
	}
}

func TestUninstallKeepsData(t *testing.T) {
	server := newPracticeServer(t)
	if err := server.uninstall(); err == nil {
		t.Fatal("removed something that was never installed")
	}
	if err := server.install(installChoice{}); err != nil {
		t.Fatal(err)
	}
	if err := server.uninstall(); err != nil {
		t.Fatal(err)
	}
	for name, stays := range map[string]bool{serverProgramPath: false, serverUnitPath: false, serverSettingsPath: true} {
		if _, err := os.Stat(server.path(name)); (err == nil) != stays {
			t.Errorf("%s: stays = %t, want %t", name, err == nil, stays)
		}
	}
}

func TestInstallChoice(t *testing.T) {
	for name, test := range map[string]struct {
		args  []string
		valid bool
	}{
		"nothing":               {nil, true},
		"a domain":              {[]string{"--domain", "https://Checks.Example.com/"}, true},
		"behind a proxy":        {[]string{"--domain", "checks.example.com", "--behind-proxy", "--port", "9000"}, true},
		"a proxy, no domain":    {[]string{"--behind-proxy"}, false},
		"a domain without flag": {[]string{"checks.example.com"}, false},
		"an IP address":         {[]string{"--domain", "192.0.2.10"}, false},
		"a path":                {[]string{"--domain", "example.com/checks"}, false},
		"a low port":            {[]string{"--port", "80"}, false},
		"next to a VPN":         {[]string{"--domain", "checks.example.com", "--https-port", "9443"}, true},
		"a low HTTPS port":      {[]string{"--domain", "checks.example.com", "--https-port", "80"}, false},
		"two ways for HTTPS":    {[]string{"--domain", "checks.example.com", "--https-port", "9443", "--behind-proxy"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseInstallChoice(test.args, io.Discard); (err == nil) != test.valid {
				t.Fatalf("error = %v, want valid = %t", err, test.valid)
			}
		})
	}
}

func TestCommands(t *testing.T) {
	server := newPracticeServer(t)
	if err := server.install(installChoice{}); err != nil {
		t.Fatal(err)
	}
	for args, test := range map[string]struct {
		code int
		want string
	}{
		"version":                  {0, "v1.2.3"},
		"help":                     {0, "sudo site-checker install"},
		"instal":                   {2, `no command "instal"`},
		"install --help":           {2, "--behind-proxy"},
		"install --domain 1.2.3.4": {2, "domain is not right"},
		"password":                 {0, "Password:"},
	} {
		t.Run(args, func(t *testing.T) {
			var out strings.Builder
			server.out = &out
			if code := runCommand(strings.Fields(args), "v1.2.3", server.serverInstaller, &out, &out); code != test.code {
				t.Errorf("exit code = %d, want %d", code, test.code)
			}
			if !strings.Contains(out.String(), test.want) {
				t.Errorf("%q is missing in:\n%s", test.want, out.String())
			}
		})
	}
}
