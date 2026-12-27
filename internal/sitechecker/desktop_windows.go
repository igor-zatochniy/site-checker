package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unsafe"
)

const (
	errorSharingViolation = syscall.Errno(32)

	boxOK        = 0x00000
	boxOKCancel  = 0x00001
	boxError     = 0x00010
	boxNote      = 0x00040
	boxInFront   = 0x10000
	boxChoseOK   = 1
	showNormal   = 1
	showRestored = 9

	protocolAssociation   = 0x1000
	associatedProgram     = 2
	limitedInformation    = 0x1000
	browserWindowClass    = "Chrome_WidgetWin_1"
	panelWindowTitleEnd   = "Site Checker"
	browserWindowArgument = "--app="
)

// These browsers can show the panel in a window of its own, without tabs and
// an address bar.
var browsersWithWindows = []string{"chrome.exe", "msedge.exe", "brave.exe", "vivaldi.exe", "chromium.exe"}

var (
	shlwapi                      = syscall.NewLazyDLL("shlwapi.dll")
	procMessageBox               = user32.NewProc("MessageBoxW")
	procFindWindowEx             = user32.NewProc("FindWindowExW")
	procGetWindowText            = user32.NewProc("GetWindowTextW")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procIsIconic                 = user32.NewProc("IsIconic")
	procShowWindow               = user32.NewProc("ShowWindow")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procQueryFullProcessImage    = kernel32.NewProc("QueryFullProcessImageNameW")
	procShellExecute             = shell32.NewProc("ShellExecuteW")
	procAssocQueryString         = shlwapi.NewProc("AssocQueryStringW")
)

// lockFile opens the file so that no other process can open it. Windows lets go
// of it when the process ends, whatever the reason.
func lockFile(path string) (func(), error) {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := syscall.CreateFile(name, syscall.GENERIC_READ|syscall.GENERIC_WRITE, 0, nil,
		syscall.OPEN_ALWAYS, syscall.FILE_ATTRIBUTE_NORMAL, 0)
	if errors.Is(err, errorSharingViolation) {
		return nil, errAlreadyRunning
	}
	if err != nil {
		return nil, &os.PathError{Op: "lock", Path: path, Err: err}
	}
	return func() { _ = syscall.CloseHandle(handle) }, nil
}

// windowsShell has no window of its own: the program lives by the clock.
type windowsShell struct{}

func newDesktopShell() desktopShell {
	return windowsShell{}
}

// Open shows the panel in a window of its own if the usual browser can do that,
// and in a tab otherwise.
func (windowsShell) Open(address string) error {
	browser := usualBrowser()
	if slices.Contains(browsersWithWindows, strings.ToLower(filepath.Base(browser))) {
		if showPanelWindow(browser) {
			return nil
		}
		command := exec.Command(browser, browserWindowArgument+address)
		if err := command.Start(); err == nil {
			return command.Process.Release()
		}
	}
	result, _, _ := procShellExecute.Call(0, uintptr(unsafe.Pointer(utf16Text("open"))), uintptr(unsafe.Pointer(utf16Text(address))), 0, 0, showNormal)
	if result <= 32 {
		return fmt.Errorf("ShellExecute returned %d", result)
	}
	return nil
}

// MakeRoom closes the copy of another version. Versions before 0.4.0 have a
// window that only a person can close.
func (windowsShell) MakeRoom(attempt int, dir, running, version string) bool {
	if attempt == 0 {
		window, _, _ := procFindWindow.Call(uintptr(unsafe.Pointer(utf16Text(trayClass))), uintptr(unsafe.Pointer(utf16Text(dir))))
		if window != 0 && postMessage(window, wmClose, 0, 0) {
			return true
		}
	}
	return showMessage(fmt.Sprintf(desktopOtherVersion, running, version), boxOKCancel|boxNote) == boxChoseOK
}

const desktopOtherVersion = `Site Checker %s is still open.

Close its window and press OK: version %s starts by itself. Your sites and their history stay.`

func (windowsShell) Run(ctx context.Context, program desktopProgram) error {
	return runTray(ctx, program, program.firstTime())
}

func (windowsShell) Fail(err error) {
	showMessage("Site Checker had to stop.\n\n"+err.Error(), boxOK|boxError)
}

func showMessage(text string, flags uintptr) uintptr {
	pressed, _, _ := procMessageBox.Call(0, uintptr(unsafe.Pointer(utf16Text(text))), uintptr(unsafe.Pointer(utf16Text("Site Checker"))), flags|boxInFront)
	return pressed
}

// usualBrowser is the program that opens web addresses on this computer.
func usualBrowser() string {
	path := make([]uint16, 1024)
	size := uint32(len(path))
	if failed, _, _ := procAssocQueryString.Call(protocolAssociation, associatedProgram, uintptr(unsafe.Pointer(utf16Text("http"))),
		uintptr(unsafe.Pointer(utf16Text("open"))), uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&size))); failed != 0 {
		return ""
	}
	return syscall.UTF16ToString(path)
}

// showPanelWindow brings an open panel to the front instead of opening one more.
func showPanelWindow(browser string) bool {
	for window := uintptr(0); ; {
		window, _, _ = procFindWindowEx.Call(0, window, uintptr(unsafe.Pointer(utf16Text(browserWindowClass))), 0)
		if window == 0 {
			return false
		}
		visible, _, _ := procIsWindowVisible.Call(window)
		if visible == 0 || !strings.HasSuffix(titleOf(window), panelWindowTitleEnd) || !strings.EqualFold(programOf(window), browser) {
			continue
		}
		if small, _, _ := procIsIconic.Call(window); small != 0 {
			_, _, _ = procShowWindow.Call(window, showRestored)
		}
		done, _, _ := procSetForegroundWindow.Call(window)
		return done != 0
	}
}

func titleOf(window uintptr) string {
	text := make([]uint16, 512)
	_, _, _ = procGetWindowText.Call(window, uintptr(unsafe.Pointer(&text[0])), uintptr(len(text)))
	return syscall.UTF16ToString(text)
}

func programOf(window uintptr) string {
	var id uint32
	_, _, _ = procGetWindowThreadProcessID.Call(window, uintptr(unsafe.Pointer(&id)))
	process, err := syscall.OpenProcess(limitedInformation, false, id)
	if err != nil {
		return ""
	}
	defer func() { _ = syscall.CloseHandle(process) }()
	path := make([]uint16, 1024)
	size := uint32(len(path))
	_, _, _ = procQueryFullProcessImage.Call(uintptr(process), 0, uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&size)))
	return syscall.UTF16ToString(path)
}
