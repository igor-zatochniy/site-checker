//go:build !windows

package sitechecker

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"syscall"
)

func lockFile(path string) (func(), error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errAlreadyRunning
		}
		return nil, err
	}
	return func() { _ = file.Close() }, nil
}

// terminalShell talks in the terminal window that the program runs in.
type terminalShell struct{}

func newDesktopShell() desktopShell {
	return terminalShell{}
}

func (terminalShell) Open(address string) error {
	program := "xdg-open"
	if runtime.GOOS == "darwin" {
		program = "open"
	}
	return exec.Command(program, address).Start()
}

func (terminalShell) MakeRoom(attempt int, _, running, version string) bool {
	if attempt == 0 {
		fmt.Printf(desktopOtherVersion, running, version)
	}
	return true
}

func (terminalShell) Run(ctx context.Context, program desktopProgram) error {
	fmt.Printf(desktopWelcome, program.version, program.address, program.dir)
	<-ctx.Done()
	return nil
}

func (terminalShell) Fail(err error) {
	fmt.Printf("\n  Site Checker had to stop.\n\n  %s\n\n  Press Enter to close this window.\n", err)
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

const desktopWelcome = `
  Site Checker %s is running.

  The panel:  %s
  It opens in your browser. If it does not, copy the address there.

  Keep this window open: your sites are checked while it is open.
  To stop the checks, close this window.

  Your sites and their history: %s
`

const desktopOtherVersion = `
  Site Checker %s is still open in another window.

  Close that window, and version %s starts here by itself.
  Your sites and their history stay.
`
