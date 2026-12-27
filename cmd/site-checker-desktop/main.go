// Site Checker for one computer. It needs no database and no settings: start it
// and the panel opens. On Windows the program lives by the clock.
package main

import (
	"os"

	"github.com/igor-zatochniy/site-checker/internal/sitechecker"
)

//go:generate llvm-rc -no-preprocess -fo windows/site-checker.res windows/site-checker.rc
//go:generate llvm-cvtres -machine:x64 -out:rsrc_windows_amd64.syso windows/site-checker.res
//go:generate rm windows/site-checker.res

var (
	version   = "dev"
	commit    = "none"
	buildDate = "unknown"
)

func main() {
	os.Exit(sitechecker.DesktopMain(version, commit, buildDate))
}
