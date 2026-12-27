package sitechecker

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	serverProgramPath  = "/usr/local/bin/site-checker"
	serverSettingsPath = "/etc/site-checker/site-checker.env"
	serverUnitPath     = "/etc/systemd/system/site-checker.service"
	serverDataDir      = "/var/lib/site-checker"
	serverServiceName  = "site-checker"
	defaultServerPort  = 8080
	defaultHTTPSPort   = 443

	serverStartTime       = 30 * time.Second
	serverCertificateTime = 90 * time.Second
)

// The service has a user of its own, sees only its own folder, and may do
// nothing more than answer on the ports 80 and 443.
const serverUnit = `[Unit]
Description=Site Checker
Documentation=https://github.com/igor-zatochniy/site-checker
Wants=network-online.target
After=network-online.target

[Service]
# The settings file wins over this line.
Environment=DAILY_COPIES=true
EnvironmentFile=` + serverSettingsPath + `
ExecStart=` + serverProgramPath + `
Restart=always
RestartSec=5
TimeoutStopSec=20
DynamicUser=yes
StateDirectory=site-checker
StateDirectoryMode=0700
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateDevices=yes
ProtectClock=yes
ProtectHostname=yes
ProtectKernelLogs=yes
ProtectKernelModules=yes
ProtectKernelTunables=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX
RestrictNamespaces=yes
RestrictRealtime=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallArchitectures=native
UMask=0077

[Install]
WantedBy=multi-user.target
`

const installHelp = `sudo site-checker install [--domain checks.example.com] [--behind-proxy | --https-port 8443] [--port 8080]

  --domain        the address of the panel. Site Checker gets a free certificate
                  from Let's Encrypt for it, whose terms you accept this way:
                  https://letsencrypt.org/repository/
  --behind-proxy  nginx, Caddy, or another web server on this machine already
                  answers on the ports 80 and 443 and takes care of HTTPS
  --https-port    another program, such as a VPN, keeps the port 443. The address
                  of the panel then ends with this port. The port 80 must still
                  be free, because Let's Encrypt asks there
  --port          the port on this machine only, 8080 by default

Without a domain the panel opens only on the server itself and through SSH.
Run the command again with a newer program to update: the sites, the settings,
and the password stay.
`

type installChoice struct {
	domain      string
	behindProxy bool
	httpsPort   int
	port        int
}

func parseInstallChoice(args []string, problems io.Writer) (installChoice, error) {
	var choice installChoice
	flags := flag.NewFlagSet("install", flag.ContinueOnError)
	flags.SetOutput(problems)
	flags.Usage = func() { _, _ = io.WriteString(problems, installHelp) }
	flags.StringVar(&choice.domain, "domain", "", "")
	flags.BoolVar(&choice.behindProxy, "behind-proxy", false, "")
	flags.IntVar(&choice.httpsPort, "https-port", 0, "")
	flags.IntVar(&choice.port, "port", 0, "")
	if err := flags.Parse(args); err != nil {
		return choice, err
	}
	refuse := func(text string) (installChoice, error) {
		_, _ = fmt.Fprintf(problems, "\n  %s\n\n", text)
		return choice, errors.New(text)
	}
	if flags.NArg() > 0 {
		return refuse(fmt.Sprintf("%q was not expected here. An address needs --domain before it.", flags.Arg(0)))
	}
	choice.domain = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(choice.domain, "https://"), "/"))
	if choice.domain != "" {
		if err := validateDomain(choice.domain); err != nil {
			return refuse("The domain is not right: " + err.Error() + ".")
		}
	}
	if choice.behindProxy && choice.domain == "" {
		return refuse("With --behind-proxy, give the address of the panel too: --domain checks.example.com.")
	}
	if choice.behindProxy && choice.httpsPort != 0 {
		return refuse("With --behind-proxy the other web server takes care of HTTPS, so --https-port has no use.")
	}
	if choice.httpsPort != 0 && choice.httpsPort != defaultHTTPSPort && (choice.httpsPort < 1024 || choice.httpsPort > 65535) {
		return refuse("The port for HTTPS must be 443 or between 1024 and 65535.")
	}
	if choice.port != 0 && (choice.port < 1024 || choice.port > 65535) {
		return refuse("The port must be between 1024 and 65535.")
	}
	return choice, nil
}

// serverInstaller turns a fresh Linux server into a Site Checker: one program,
// one service, one folder with data.
type serverInstaller struct {
	version string
	out     io.Writer
	root    string // "" except in tests
	program func() (string, error)
	isRoot  func() bool
	run     func(name string, args ...string) error
	// reach asks an address until it answers or the time is over.
	reach    func(address string, patience time.Duration) error
	freePort func(port int) bool
}

func newServerInstaller(version string, out io.Writer) *serverInstaller {
	return &serverInstaller{
		version:  version,
		out:      out,
		program:  os.Executable,
		isRoot:   func() bool { return os.Geteuid() == 0 },
		run:      runQuietly,
		reach:    reachAddress,
		freePort: portIsFree,
	}
}

func (s *serverInstaller) path(name string) string {
	return filepath.Join(s.root, filepath.FromSlash(name))
}

func (s *serverInstaller) say(format string, values ...any) {
	_, _ = fmt.Fprintf(s.out, format, values...)
}

func (s *serverInstaller) ready() error {
	if s.root == "" && runtime.GOOS != "linux" {
		return errors.New("this command sets up a Linux server. On your own computer just start the program")
	}
	if !s.isRoot() {
		return errors.New("this needs the rights of the administrator: put sudo before the command")
	}
	return nil
}

func (s *serverInstaller) install(choice installChoice) error {
	if err := s.ready(); err != nil {
		return err
	}
	if _, err := os.Stat(s.path("/run/systemd/system")); err != nil {
		return errors.New("this server does not run systemd, so the program cannot start by itself. The README shows how to run it in Docker")
	}
	before, err := s.readSettings()
	if err != nil {
		return err
	}
	update := before != ""
	settings := before
	if !update {
		settings = freshSettings()
	}
	settings = choice.apply(settings)
	if err := s.checkPorts(before, settings); err != nil {
		return err
	}

	if err := s.copyProgram(); err != nil {
		return fmt.Errorf("copy the program: %w", err)
	}
	if err := s.write(serverSettingsPath, string(settings), 0o600); err != nil {
		return err
	}
	if err := s.write(serverUnitPath, serverUnit, 0o644); err != nil {
		return err
	}
	for _, step := range [][]string{{"daemon-reload"}, {"enable", serverServiceName}, {"restart", serverServiceName}} {
		if err := s.run("systemctl", step...); err != nil {
			return err
		}
	}
	local := "http://" + localAddress(settings.port())
	if err := s.reach(local+"/healthz", serverStartTime); err != nil {
		return fmt.Errorf("the program does not start. Its own words are in: journalctl -u %s -n 30", serverServiceName)
	}

	if update {
		s.say("\n  Site Checker is updated to %s. The sites and settings stayed.\n", strings.TrimPrefix(s.version, "v"))
	} else {
		s.say("\n  Site Checker %s is running and starts together with the server.\n", strings.TrimPrefix(s.version, "v"))
	}
	if domain := settings.get("HTTPS_DOMAIN"); domain != "" {
		s.say("\n  Getting a certificate for %s ...\n", domain)
		if err := s.reach("https://"+hostWithPort(domain, settings.httpsPort())+"/healthz", serverCertificateTime); err != nil {
			s.say("\n  The panel is not open from the internet yet. Check two things:\n"+
				"  - the domain %s leads to the address of this server;\n"+
				"  - the firewall lets in the ports 80 and %d.\n"+
				"  Site Checker keeps trying by itself. What it says: journalctl -u %s\n", domain, settings.httpsPort(), serverServiceName)
		}
	}
	s.describe(settings)
	return nil
}

func (s *serverInstaller) describe(settings serverSettings) {
	port := settings.port()
	switch address := settings.get("PANEL_URL"); {
	case address == "":
		s.say("\n  The panel is open only on this server. To see it, run on your computer:\n"+
			"      ssh -L 8081:localhost:%d root@THIS-SERVER\n"+
			"  and open http://localhost:8081\n", port)
	case settings.get("HTTPS_DOMAIN") == "":
		s.say("\n  The panel:  %s\n\n  Let your web server send this address to the program. For nginx:\n"+
			"      location / {\n"+
			"          proxy_pass http://127.0.0.1:%d;\n"+
			"          proxy_set_header Host $host;\n"+
			"          proxy_set_header X-Forwarded-Proto $scheme;\n"+
			"          client_max_body_size 512m;\n"+
			"      }\n", address, port)
	default:
		s.say("\n  The panel:  %s\n", address)
	}
	s.say("  Password:   %s\n\n  Keep the password in a safe place. To see it again: sudo site-checker password\n\n", settings.get("API_KEY"))
}

func (s *serverInstaller) showPassword() error {
	if err := s.ready(); err != nil {
		return err
	}
	settings, err := s.readSettings()
	if err != nil {
		return err
	}
	if settings == "" {
		return errors.New("there is no Site Checker here. To install it: sudo ./site-checker install")
	}
	s.describe(settings)
	return nil
}

func (s *serverInstaller) uninstall() error {
	if err := s.ready(); err != nil {
		return err
	}
	if _, err := os.Stat(s.path(serverUnitPath)); errors.Is(err, fs.ErrNotExist) {
		return errors.New("there is no Site Checker here")
	}
	if err := s.run("systemctl", "disable", "--now", serverServiceName); err != nil {
		return err
	}
	for _, name := range []string{serverUnitPath, serverProgramPath} {
		if err := os.Remove(s.path(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	if err := s.run("systemctl", "daemon-reload"); err != nil {
		return err
	}
	s.say("\n  Site Checker is removed. The sites and their history stay in %s,\n"+
		"  the settings and the password in %s.\n\n", serverDataDir, filepath.Dir(serverSettingsPath))
	return nil
}

// checkPorts finds out who else answers there before anything is changed. The
// ports that the running program holds itself are fine.
func (s *serverInstaller) checkPorts(before, settings serverSettings) error {
	var own []int
	if before != "" && s.run("systemctl", "is-active", "--quiet", serverServiceName) == nil {
		own = before.ports()
	}
	for _, port := range settings.ports() {
		switch {
		case slices.Contains(own, port) || s.freePort(port):
		case port == settings.port():
			return fmt.Errorf("another program uses the port %d. Choose another one, for example: --port %d", port, port+1)
		case port == defaultHTTPSPort:
			return fmt.Errorf("another program already answers on the port 443. If it is a web server such as nginx, let it pass the panel on:\n"+
				"      sudo %[1]s install --domain %[2]s --behind-proxy\n"+
				"  If it is something else, such as a VPN, give the panel a port of its own:\n"+
				"      sudo %[1]s install --domain %[2]s --https-port 8443", os.Args[0], settings.get("HTTPS_DOMAIN"))
		case port == settings.httpsPort():
			return fmt.Errorf("another program uses the port %d. Choose another one, for example: --https-port %d", port, port+1)
		default:
			return fmt.Errorf("another program, such as nginx, already answers on the port %d. Let it pass the panel on:\n"+
				"      sudo %s install --domain %s --behind-proxy", port, os.Args[0], settings.get("HTTPS_DOMAIN"))
		}
	}
	return nil
}

func (s *serverInstaller) copyProgram() error {
	source, err := s.program()
	if err != nil {
		return err
	}
	target := s.path(serverProgramPath)
	if sameFile(source, target) {
		return nil
	}
	content, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	return s.write(serverProgramPath, string(content), 0o755)
}

func sameFile(a, b string) bool {
	first, err := os.Stat(a)
	if err != nil {
		return false
	}
	second, err := os.Stat(b)
	return err == nil && os.SameFile(first, second)
}

// write replaces a file at once: a running program cannot be written over.
func (s *serverInstaller) write(name, content string, mode os.FileMode) error {
	path := s.path(name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := replaceFile(path, []byte(content)); err != nil {
		return err
	}
	return os.Chmod(path, mode)
}

// serverSettings is the text of the settings file. Only the lines that a person
// asked for change: the rest, with its comments, stays as somebody wrote it.
type serverSettings string

func freshSettings() serverSettings {
	settings := serverSettings("# Settings of Site Checker. After a change: sudo systemctl restart site-checker\n" +
		"# API_KEY is the password of the panel.\n")
	for _, line := range [][2]string{
		{"API_KEY", strings.ToLower(rand.Text())},
		{"APP_ENV", "production"},
		{"APP_ROLE", "all"},
		{"STORAGE_TYPE", storageTypeFile},
		{"QUEUE_TYPE", "memory"},
		{"DATA_DIR", serverDataDir},
		{"HEALTH_ADDR", localAddress(defaultServerPort)},
	} {
		settings = settings.set(line[0], line[1])
	}
	return settings
}

func localAddress(port int) string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
}

func (c installChoice) apply(settings serverSettings) serverSettings {
	if c.port != 0 {
		settings = settings.set("HEALTH_ADDR", localAddress(c.port))
	}
	if c.domain != "" {
		settings = settings.set("PANEL_URL", "https://"+c.domain)
		if c.behindProxy {
			settings = settings.set("HTTPS_DOMAIN", "")
		} else {
			settings = settings.set("HTTPS_DOMAIN", c.domain)
		}
	}
	switch c.httpsPort {
	case 0:
	case defaultHTTPSPort:
		settings = settings.set("HTTPS_ADDR", "")
	default:
		settings = settings.set("HTTPS_ADDR", ":"+strconv.Itoa(c.httpsPort))
	}
	if domain := settings.get("HTTPS_DOMAIN"); domain != "" && (c.domain != "" || c.httpsPort != 0) {
		settings = settings.set("PANEL_URL", "https://"+hostWithPort(domain, settings.httpsPort()))
	}
	return settings
}

// hostWithPort leaves out the port that browsers use by themselves.
func hostWithPort(host string, port int) string {
	if port == defaultHTTPSPort {
		return host
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func settingOf(line string) (name, value string) {
	name, value, found := strings.Cut(strings.TrimSpace(line), "=")
	if !found || strings.HasPrefix(name, "#") {
		return "", ""
	}
	return name, strings.Trim(value, `"'`)
}

func (s serverSettings) get(name string) string {
	var last string
	for line := range strings.Lines(string(s)) {
		if found, value := settingOf(line); found == name {
			last = value
		}
	}
	return last
}

// set changes one line, or removes it if there is no value.
func (s serverSettings) set(name, value string) serverSettings {
	var text strings.Builder
	for line := range strings.Lines(string(s)) {
		if found, _ := settingOf(line); found != name {
			text.WriteString(strings.TrimRight(line, "\r\n") + "\n")
		}
	}
	if value != "" {
		text.WriteString(name + "=" + value + "\n")
	}
	return serverSettings(text.String())
}

// port is where the program answers on the server itself.
func (s serverSettings) port() int {
	return s.portOf("HEALTH_ADDR", defaultServerPort)
}

func (s serverSettings) httpsPort() int {
	return s.portOf("HTTPS_ADDR", defaultHTTPSPort)
}

func (s serverSettings) portOf(name string, usual int) int {
	_, text, err := net.SplitHostPort(s.get(name))
	if err != nil {
		return usual
	}
	port, err := strconv.Atoi(text)
	if err != nil {
		return usual
	}
	return port
}

func (s serverSettings) ports() []int {
	ports := []int{s.port()}
	if s.get("HTTPS_DOMAIN") != "" {
		ports = append(ports, s.httpsPort(), s.portOf("HTTPS_REDIRECT_ADDR", 80))
	}
	return ports
}

func (s *serverInstaller) readSettings() (serverSettings, error) {
	content, err := os.ReadFile(s.path(serverSettingsPath))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("read the settings: %w", err)
	}
	return serverSettings(content), nil
}

func runQuietly(name string, args ...string) error {
	output, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return nil
}

func reachAddress(address string, patience time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), patience)
	defer cancel()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 20 * time.Second}
	for {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return nil
			}
			err = fmt.Errorf("status %d", response.StatusCode)
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Second):
		}
	}
}

func portIsFree(port int) bool {
	listener, err := net.Listen("tcp", ":"+strconv.Itoa(port))
	if err != nil {
		return false
	}
	return listener.Close() == nil
}
