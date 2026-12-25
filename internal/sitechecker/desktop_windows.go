package sitechecker

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

const errorSharingViolation = syscall.Errno(32)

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

// openInBrowser asks Windows itself, without starting a helper program.
func openInBrowser(url string) error {
	verb, err := syscall.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := syscall.UTF16PtrFromString(url)
	if err != nil {
		return err
	}
	const showNormal = 1
	result, _, _ := syscall.NewLazyDLL("shell32.dll").NewProc("ShellExecuteW").Call(
		0, uintptr(unsafe.Pointer(verb)), uintptr(unsafe.Pointer(target)), 0, 0, showNormal)
	if result <= 32 {
		return fmt.Errorf("ShellExecute returned %d", result)
	}
	return nil
}

func setWindowTitle(title string) {
	if text, err := syscall.UTF16PtrFromString(title); err == nil {
		_, _, _ = syscall.NewLazyDLL("kernel32.dll").NewProc("SetConsoleTitleW").Call(uintptr(unsafe.Pointer(text)))
	}
}
