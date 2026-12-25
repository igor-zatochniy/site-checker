// Site Checker for one computer. It needs no database and no settings: start it
// and the panel opens in the browser.
package main

import (
	"os"

	"github.com/igor-zatochniy/site-checker/internal/sitechecker"
)

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func main() {
	os.Exit(sitechecker.DesktopMain(version, commit, buildDate))
}
