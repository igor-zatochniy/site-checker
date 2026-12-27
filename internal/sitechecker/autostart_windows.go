package sitechecker

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

const (
	autostartName = "Site Checker"
	runKey        = `Software\Microsoft\Windows\CurrentVersion\Run`
	// Windows writes here when a person turns a program off in its own list of
	// startup apps. An odd first byte means off.
	runApprovalKey = `Software\Microsoft\Windows\CurrentVersion\Explorer\StartupApproved\Run`

	currentUser       = uintptr(syscall.HKEY_CURRENT_USER)
	registryString    = 1
	registryAnyType   = 0xffff
	errorFileNotFound = 2
)

var (
	advapi32              = syscall.NewLazyDLL("advapi32.dll")
	procRegGetValue       = advapi32.NewProc("RegGetValueW")
	procRegSetKeyValue    = advapi32.NewProc("RegSetKeyValueW")
	procRegDeleteKeyValue = advapi32.NewProc("RegDeleteKeyValueW")
)

// windowsAutostart is an entry in the person's own list of startup apps. It
// needs no administrator.
type windowsAutostart struct {
	command string
}

// newAutostart keeps the entry up to date: after an update the program is
// usually another file.
func newAutostart() autostart {
	program, err := os.Executable()
	if err != nil {
		return nil
	}
	start := windowsAutostart{command: `"` + program + `" ` + backgroundArgument}
	if saved, err := registryText(runKey, autostartName); err == nil && !strings.EqualFold(saved, start.command) {
		_ = start.save()
	}
	return start
}

func (a windowsAutostart) Enabled() bool {
	if _, err := registryText(runKey, autostartName); err != nil {
		return false
	}
	approval, err := registryValue(runApprovalKey, autostartName)
	return err != nil || len(approval) == 0 || approval[0]%2 == 0
}

func (a windowsAutostart) Set(enabled bool) error {
	if !enabled {
		return forgetRegistryValue(runKey, autostartName)
	}
	if err := forgetRegistryValue(runApprovalKey, autostartName); err != nil {
		return err
	}
	return a.save()
}

func (a windowsAutostart) save() error {
	key, name := utf16Text(runKey), utf16Text(autostartName)
	value := syscall.StringToUTF16(a.command)
	if code, _, _ := procRegSetKeyValue.Call(currentUser, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(name)), registryString,
		uintptr(unsafe.Pointer(&value[0])), uintptr(len(value)*2)); code != 0 {
		return fmt.Errorf("add to the startup apps: %w", syscall.Errno(code))
	}
	return nil
}

func registryValue(key, name string) ([]byte, error) {
	content := make([]byte, 4096)
	size := uint32(len(content))
	code, _, _ := procRegGetValue.Call(currentUser, uintptr(unsafe.Pointer(utf16Text(key))), uintptr(unsafe.Pointer(utf16Text(name))),
		registryAnyType, 0, uintptr(unsafe.Pointer(&content[0])), uintptr(unsafe.Pointer(&size)))
	if code == errorFileNotFound {
		return nil, os.ErrNotExist
	}
	if code != 0 {
		return nil, fmt.Errorf("read the registry: %w", syscall.Errno(code))
	}
	return content[:size], nil
}

func registryText(key, name string) (string, error) {
	content, err := registryValue(key, name)
	if err != nil {
		return "", err
	}
	text := make([]uint16, 0, len(content)/2)
	for index := 0; index+1 < len(content); index += 2 {
		text = append(text, uint16(content[index])|uint16(content[index+1])<<8)
	}
	return syscall.UTF16ToString(text), nil
}

func forgetRegistryValue(key, name string) error {
	code, _, _ := procRegDeleteKeyValue.Call(currentUser, uintptr(unsafe.Pointer(utf16Text(key))), uintptr(unsafe.Pointer(utf16Text(name))))
	if code != 0 && code != errorFileNotFound {
		return fmt.Errorf("change the registry: %w", syscall.Errno(code))
	}
	return nil
}

// utf16Text is for texts that Windows reads during the call. They hold no zero
// characters, which are the only reason to fail.
func utf16Text(text string) *uint16 {
	converted, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return new(uint16)
	}
	return converted
}
