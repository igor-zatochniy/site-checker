package sitechecker

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"
)

const commandHelp = `Site Checker %s

  site-checker                 run with the settings from the environment
  sudo site-checker install    set up a server: the program, its service, and a password
  sudo site-checker password   show the address and the password of this server
  sudo site-checker uninstall  remove the program, but keep the sites and settings
  site-checker ask example.com open a site from other countries and show the answers
  site-checker version         show the version

"site-checker install --help" explains the choices.
`

// Command runs what a person typed after the name of the program. It returns
// the exit code.
func Command(args []string, version string) int {
	return runCommand(args, version, newServerInstaller(version, os.Stdout), os.Stdout, os.Stderr)
}

func runCommand(args []string, version string, server *serverInstaller, out, problems io.Writer) int {
	var err error
	switch args[0] {
	case "install":
		var choice installChoice
		if choice, err = parseInstallChoice(args[1:], problems); err != nil {
			return 2
		}
		err = server.install(choice)
	case "password":
		err = server.showPassword()
	case "uninstall":
		err = server.uninstall()
	case "ask":
		if len(args) != 2 {
			_, _ = fmt.Fprint(problems, "\n  Name one site: site-checker ask example.com\n\n")
			return 2
		}
		err = askAboutSite(NewOtherPlaces(Config{UserAgent: defaultUserAgent, OtherPlaces: strings.Split(defaultOtherPlaces, ",")}, NewNetworkPolicy(Config{MaxRedirects: defaultMaxRedirects})), args[1], out)
	case "version", "--version", "-v":
		_, _ = fmt.Fprintln(out, version)
	case "help", "--help", "-h":
		_, _ = fmt.Fprintf(out, commandHelp, version)
	default:
		_, _ = fmt.Fprintf(problems, "There is no command %q.\n\n", args[0])
		_, _ = fmt.Fprintf(problems, commandHelp, version)
		return 2
	}
	if err != nil {
		_, _ = fmt.Fprintf(problems, "\n  %s\n\n", sentence(err.Error()))
		return 1
	}
	return 0
}

func askAboutSite(places *OtherPlaces, address string, out io.Writer) error {
	if !strings.Contains(address, "://") {
		address = "https://" + address
	}
	ctx, cancel := context.WithTimeout(context.Background(), secondOpinionTimeout)
	defer cancel()
	answers, err := places.Ask(ctx, address, http.StatusOK, defaultHTTPTimeout)
	if err != nil {
		return err
	}
	for _, answer := range answers {
		result := fmt.Sprintf("status %d in %d ms", answer.StatusCode, answer.LatencyMS)
		if !answer.OK {
			result = answer.Error
		}
		_, _ = fmt.Fprintf(out, "  %-24s %s\n", answer.City+", "+answer.Country, result)
	}
	return nil
}

// sentence starts with a capital letter, unlike an error in Go.
func sentence(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}
