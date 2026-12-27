package sitechecker

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	trayClass    = "SiteCheckerIcon"
	trayLookTime = 3 * time.Second
	// Windows gives a program about five seconds to end when it shuts down.
	trayGoodbyeTime = 4 * time.Second

	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmNull            = 0x0000
	wmContextMenu     = 0x007b
	wmUser            = 0x0400
	wmTray            = 0x8000 + 1
	wmTrayEnd         = 0x8000 + 2
	ninSelect         = wmUser + 0
	ninKeySelect      = wmUser + 1
	ninBalloonClick   = wmUser + 5

	nimAdd        = 0
	nimModify     = 1
	nimDelete     = 2
	nimSetVersion = 4
	nifMessage    = 0x01
	nifIcon       = 0x02
	nifTip        = 0x04
	nifInfo       = 0x10
	nifShowTip    = 0x80
	trayVersion   = 4

	balloonOwnIcon = 0x04
	balloonLarge   = 0x20

	menuText      = 0x0000
	menuDisabled  = 0x0002 | 0x0001
	menuChecked   = 0x0008
	menuSeparator = 0x0800

	trackBottom      = 0x0020
	trackRightButton = 0x0002
	trackReturn      = 0x0100

	smallIconWidth, smallIconHeight = 49, 50
	bigIconWidth, bigIconHeight     = 11, 12
	imageIcon                       = 1
	standardIcon                    = 32512
)

const (
	trayOpen = iota + 1
	trayAutostart
	trayAwake
	trayQuit
)

var (
	user32                    = syscall.NewLazyDLL("user32.dll")
	shell32                   = syscall.NewLazyDLL("shell32.dll")
	procRegisterClass         = user32.NewProc("RegisterClassExW")
	procCreateWindow          = user32.NewProc("CreateWindowExW")
	procDefWindowProc         = user32.NewProc("DefWindowProcW")
	procDestroyWindow         = user32.NewProc("DestroyWindow")
	procFindWindow            = user32.NewProc("FindWindowW")
	procGetMessage            = user32.NewProc("GetMessageW")
	procDispatchMessage       = user32.NewProc("DispatchMessageW")
	procPostMessage           = user32.NewProc("PostMessageW")
	procPostQuitMessage       = user32.NewProc("PostQuitMessage")
	procRegisterWindowMessage = user32.NewProc("RegisterWindowMessageW")
	procSetForegroundWindow   = user32.NewProc("SetForegroundWindow")
	procCreatePopupMenu       = user32.NewProc("CreatePopupMenu")
	procAppendMenu            = user32.NewProc("AppendMenuW")
	procSetMenuDefaultItem    = user32.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu        = user32.NewProc("TrackPopupMenuEx")
	procDestroyMenu           = user32.NewProc("DestroyMenu")
	procLoadImage             = user32.NewProc("LoadImageW")
	procLoadIcon              = user32.NewProc("LoadIconW")
	procGetSystemMetrics      = user32.NewProc("GetSystemMetrics")
	procNotifyIcon            = shell32.NewProc("Shell_NotifyIconW")
	procGetModuleHandle       = kernel32.NewProc("GetModuleHandleW")
)

// notifyIconData is NOTIFYICONDATAW.
type notifyIconData struct {
	size            uint32
	window          uintptr
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            uintptr
	tip             [128]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	version         uint32
	infoTitle       [64]uint16
	infoFlags       uint32
	guid            [16]byte
	balloonIcon     uintptr
}

type windowClass struct {
	size       uint32
	style      uint32
	procedure  uintptr
	classExtra int32
	extra      int32
	instance   uintptr
	icon       uintptr
	cursor     uintptr
	background uintptr
	menuName   *uint16
	className  *uint16
	smallIcon  uintptr
}

type windowMessage struct {
	window  uintptr
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	x, y    int32
	_       uint32
}

// trayIcon is the program by the clock: its colour says how the sites are, a
// click opens the panel, and the menu holds the rest.
type trayIcon struct {
	program        desktopProgram
	window         atomic.Uintptr
	taskbarCreated uint32

	mu     sync.Mutex
	shown  bool
	glance sitesGlance
	icons  map[glanceMood]uintptr
	large  map[glanceMood]uintptr
}

// runTray shows the icon until the context ends.
func runTray(ctx context.Context, program desktopProgram, welcome bool) error {
	tray := &trayIcon{program: program, glance: sitesGlance{mood: glanceGood, text: "Starting"}}
	created, ended := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(ended)
		// Windows sends the messages of a window to the thread that made it.
		runtime.LockOSThread()
		tray.listen(created)
	}()
	if err := <-created; err != nil {
		return err
	}
	defer func() {
		tray.hide()
		postMessage(tray.window.Load(), wmTrayEnd, 0, 0)
		<-ended
	}()

	tray.look(ctx, true)
	if welcome {
		tray.say("Site Checker is here, by the clock", "It goes on checking when you close the panel. A click opens the panel, and a right click has the rest.", glanceGood)
	}
	ticker := time.NewTicker(trayLookTime)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			tray.look(ctx, false)
		}
	}
}

func (t *trayIcon) listen(created chan<- error) {
	instance, _, _ := procGetModuleHandle.Call(0)
	class := windowClass{procedure: syscall.NewCallback(t.handle), instance: instance, className: utf16Text(trayClass)}
	class.size = uint32(unsafe.Sizeof(class))
	if atom, _, err := procRegisterClass.Call(uintptr(unsafe.Pointer(&class))); atom == 0 && !errors.Is(err, syscall.Errno(1410)) {
		created <- fmt.Errorf("register the window of the icon: %w", err)
		return
	}
	t.icons = loadIcons(instance, smallIconWidth, smallIconHeight)
	t.large = loadIcons(instance, bigIconWidth, bigIconHeight)
	message, _, _ := procRegisterWindowMessage.Call(uintptr(unsafe.Pointer(utf16Text("TaskbarCreated"))))
	t.taskbarCreated = uint32(message)
	// The title names the data folder, so that another version finds the copy
	// that it replaces. The window itself is never shown.
	window, _, err := procCreateWindow.Call(0, uintptr(unsafe.Pointer(utf16Text(trayClass))), uintptr(unsafe.Pointer(utf16Text(t.program.dir))),
		0, 0, 0, 0, 0, 0, 0, instance, 0)
	if window == 0 {
		created <- fmt.Errorf("create the window of the icon: %w", err)
		return
	}
	t.window.Store(window)
	created <- nil
	var next windowMessage
	for {
		if got, _, _ := procGetMessage.Call(uintptr(unsafe.Pointer(&next)), 0, 0, 0); got == 0 || int32(got) == -1 {
			return
		}
		_, _, _ = procDispatchMessage.Call(uintptr(unsafe.Pointer(&next)))
	}
}

func (t *trayIcon) handle(window uintptr, message uint32, wParam, lParam uintptr) uintptr {
	switch message {
	case wmTray:
		switch uint32(lParam & 0xffff) {
		case ninSelect, ninKeySelect, ninBalloonClick:
			go t.program.open()
		case wmContextMenu:
			t.menu(window, int32(int16(wParam&0xffff)), int32(int16(wParam>>16&0xffff)))
		}
		return 0
	case wmClose:
		t.program.quit()
		return 0
	case wmQueryEndSession:
		return 1
	case wmEndSession:
		if wParam != 0 {
			t.program.quit()
			select {
			case <-t.program.stopped:
			case <-time.After(trayGoodbyeTime):
			}
		}
		return 0
	case wmTrayEnd:
		_, _, _ = procDestroyWindow.Call(window)
		return 0
	case wmDestroy:
		_, _, _ = procPostQuitMessage.Call(0)
		return 0
	}
	if message == t.taskbarCreated && message != 0 {
		// The taskbar has started again and forgot all the icons.
		t.mu.Lock()
		t.shown = false
		t.show()
		t.mu.Unlock()
		return 0
	}
	result, _, _ := procDefWindowProc.Call(window, uintptr(message), wParam, lParam)
	return result
}

// look asks how the sites are and tells the news.
func (t *trayIcon) look(ctx context.Context, first bool) {
	glance, err := t.program.glance(ctx)
	if err != nil {
		return
	}
	t.mu.Lock()
	before := t.glance
	t.glance = glance
	if !t.shown || before.mood != glance.mood || before.text != glance.text {
		t.show()
	}
	t.mu.Unlock()
	if first || t.program.messages() {
		return
	}
	if title, text := glance.newsSince(before, time.Now()); title != "" {
		mood := glanceGood
		if len(glance.down) > 0 {
			mood = glanceDown
		}
		t.say(title, text, mood)
	}
}

// show draws the icon as the last look saw it. If the taskbar is not there yet,
// the next look tries again.
func (t *trayIcon) show() {
	data := t.data(nifMessage | nifIcon | nifTip | nifShowTip)
	data.icon = t.icons[t.glance.mood]
	data.callbackMessage = wmTray
	copyText(data.tip[:], t.glance.text+"\nSite Checker")
	if t.shown {
		t.shown = notifyIcon(nimModify, data)
		return
	}
	if t.shown = notifyIcon(nimAdd, data); t.shown {
		data.version = trayVersion
		notifyIcon(nimSetVersion, data)
	}
}

func (t *trayIcon) say(title, text string, mood glanceMood) {
	t.mu.Lock()
	defer t.mu.Unlock()
	data := t.data(nifInfo)
	data.infoFlags, data.balloonIcon = balloonOwnIcon|balloonLarge, t.large[mood]
	copyText(data.infoTitle[:], title)
	copyText(data.info[:], text)
	notifyIcon(nimModify, data)
}

func (t *trayIcon) hide() {
	t.mu.Lock()
	defer t.mu.Unlock()
	notifyIcon(nimDelete, t.data(0))
	t.shown = false
}

func (t *trayIcon) data(flags uint32) *notifyIconData {
	data := &notifyIconData{window: t.window.Load(), id: 1, flags: flags}
	data.size = uint32(unsafe.Sizeof(*data))
	return data
}

func (t *trayIcon) menu(window uintptr, x, y int32) {
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer func() { _, _, _ = procDestroyMenu.Call(menu) }()
	add := func(flags, command uintptr, text string) {
		_, _, _ = procAppendMenu.Call(menu, flags, command, uintptr(unsafe.Pointer(utf16Text(text))))
	}
	check := func(command uintptr, text string, checked bool) {
		flags := uintptr(menuText)
		if checked {
			flags |= menuChecked
		}
		add(flags, command, text)
	}
	t.mu.Lock()
	state := t.glance.text
	t.mu.Unlock()
	add(menuDisabled, 0, state)
	add(menuSeparator, 0, "")
	add(menuText, trayOpen, "Open Site Checker")
	_, _, _ = procSetMenuDefaultItem.Call(menu, trayOpen, 0)
	add(menuSeparator, 0, "")
	start, awake := t.program.autostart, t.program.keepAwake
	if start != nil {
		check(trayAutostart, "Start with Windows", start.Enabled())
	}
	if awake != nil {
		check(trayAwake, "Keep this computer awake", awake.Enabled())
	}
	add(menuSeparator, 0, "")
	add(menuText, trayQuit, "Stop the checks and quit")

	// Without these two calls the menu stays open after a click elsewhere.
	_, _, _ = procSetForegroundWindow.Call(window)
	chosen, _, _ := procTrackPopupMenu.Call(menu, trackBottom|trackRightButton|trackReturn, uintptr(x), uintptr(y), window, 0)
	postMessage(window, wmNull, 0, 0)

	var err error
	switch chosen {
	case trayOpen:
		go t.program.open()
	case trayAutostart:
		err = start.Set(!start.Enabled())
	case trayAwake:
		err = awake.Set(!awake.Enabled())
	case trayQuit:
		t.program.quit()
	}
	if err != nil {
		go showMessage("This was not saved.\n\n"+err.Error(), boxOK|boxError)
	}
}

// loadIcons takes the pictures of the size that this screen needs. A program
// without them, such as a test, gets the standard icon.
func loadIcons(instance uintptr, width, height uintptr) map[glanceMood]uintptr {
	wide, _, _ := procGetSystemMetrics.Call(width)
	high, _, _ := procGetSystemMetrics.Call(height)
	icons := map[glanceMood]uintptr{}
	for mood, name := range map[glanceMood]string{glanceGood: "APPICON", glanceDown: "DOWNICON", glanceQuiet: "QUIETICON"} {
		icon, _, _ := procLoadImage.Call(instance, uintptr(unsafe.Pointer(utf16Text(name))), imageIcon, wide, high, 0)
		if icon == 0 {
			icon, _, _ = procLoadIcon.Call(0, standardIcon)
		}
		icons[mood] = icon
	}
	return icons
}

func notifyIcon(action uintptr, data *notifyIconData) bool {
	done, _, _ := procNotifyIcon.Call(action, uintptr(unsafe.Pointer(data)))
	return done != 0
}

func postMessage(window uintptr, message uint32, wParam, lParam uintptr) bool {
	done, _, _ := procPostMessage.Call(window, uintptr(message), wParam, lParam)
	return done != 0
}

// copyText cuts a text that is too long. The last place is for the zero that
// ends it.
func copyText(target []uint16, text string) {
	converted, err := syscall.UTF16FromString(text)
	if err != nil {
		return
	}
	copy(target[:len(target)-1], converted)
}
