package sitechecker

import (
	"fmt"
	"io"
	"os"
	"unicode"
	"unicode/utf8"
)

const commandHelp = `Site Checker %s

  site-checker                 run with the settings from the environment
  sudo site-checker install    set up a server: the program, its service, and a password
  sudo site-checker password   show the address and the password of this server
  sudo site-checker uninstall  remove the program, but keep the sites and settings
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

// sentence starts with a capital letter, unlike an error in Go.
func sentence(text string) string {
	first, size := utf8.DecodeRuneInString(text)
	return string(unicode.ToUpper(first)) + text[size:]
}
