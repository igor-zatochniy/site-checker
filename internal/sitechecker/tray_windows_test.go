package sitechecker

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
	"unsafe"
)

func TestDesktopIconQuitsForAnotherVersion(t *testing.T) {
	if size := unsafe.Sizeof(notifyIconData{}); size != 976 {
		t.Fatalf("NOTIFYICONDATAW has %d bytes, want 976", size)
	}
	ctx, quit := context.WithCancel(t.Context())
	defer quit()
	dir := t.TempDir()
	done := make(chan error, 1)
	go func() {
		done <- runTray(ctx, desktopProgram{
			dir: dir, open: func() {}, quit: quit,
			glance: func(context.Context) (sitesGlance, error) {
				return sitesGlance{mood: glanceDown, text: "a.example is down"}, nil
			},
			messages: func() bool { return false },
		}, true)
	}()
	deadline := time.Now().Add(20 * time.Second)
	for {
		if window, _, _ := procFindWindow.Call(uintptr(unsafe.Pointer(utf16Text(trayClass))), uintptr(unsafe.Pointer(utf16Text(dir)))); window != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the window of the icon did not appear")
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !(windowsShell{}).MakeRoom(0, dir, "1.2.3", "1.3.0") {
		t.Fatal("the other version was not asked to close")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the icon stayed")
	}
}

func TestDesktopStartsWithWindows(t *testing.T) {
	if saved, err := registryText(runKey, autostartName); err == nil {
		t.Skipf("this computer already starts %s", saved)
	}
	t.Cleanup(func() { _ = forgetRegistryValue(runKey, autostartName) })
	start := newAutostart()
	if start.Enabled() {
		t.Fatal("nobody asked for it yet")
	}
	if err := start.Set(true); err != nil || !start.Enabled() {
		t.Fatalf("enabled = %t, error = %v", start.Enabled(), err)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	want := `"` + program + `" --background`
	if saved, err := registryText(runKey, autostartName); err != nil || saved != want {
		t.Fatalf("command = %q, error = %v", saved, err)
	}
	// After an update the entry leads to the new file.
	old := windowsAutostart{command: `"` + filepath.Join(t.TempDir(), "old.exe") + `" --background`}
	if err := old.save(); err != nil {
		t.Fatal(err)
	}
	newAutostart()
	if saved, _ := registryText(runKey, autostartName); saved != want {
		t.Fatalf("command after an update = %q", saved)
	}
	if err := start.Set(false); err != nil || start.Enabled() {
		t.Fatalf("enabled = %t, error = %v", start.Enabled(), err)
	}
	if err := start.Set(false); err != nil {
		t.Fatalf("turning it off twice: %v", err)
	}
}
