package sitechecker

import (
	"fmt"
	"syscall"
	"unsafe"
)

const (
	powerRequestSimpleString   = 1
	powerRequestSystemRequired = 1
	powerOnBattery             = 0

	awakeReason = "Site Checker is checking your sites"
)

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procPowerCreateRequest = kernel32.NewProc("PowerCreateRequest")
	procPowerSetRequest    = kernel32.NewProc("PowerSetRequest")
	procPowerClearRequest  = kernel32.NewProc("PowerClearRequest")
	procGetPowerStatus     = kernel32.NewProc("GetSystemPowerStatus")
)

// windowsPower asks Windows to stay awake with a power request. The command
// "powercfg /requests" shows it with the reason.
type windowsPower struct {
	request uintptr
}

func newComputerPower() computerPower {
	return &windowsPower{}
}

type reasonContext struct {
	version uint32
	flags   uint32
	reason  *uint16
	_       [2]uintptr // the union has a longer form that is not used here
}

func (p *windowsPower) StayAwake(stay bool) error {
	if p.request == 0 {
		if !stay {
			return nil
		}
		reason, err := syscall.UTF16PtrFromString(awakeReason)
		if err != nil {
			return err
		}
		about := reasonContext{flags: powerRequestSimpleString, reason: reason}
		request, _, err := procPowerCreateRequest.Call(uintptr(unsafe.Pointer(&about)))
		if request == 0 || request == uintptr(syscall.InvalidHandle) {
			return fmt.Errorf("create a power request: %w", err)
		}
		p.request = request
	}
	change := procPowerClearRequest
	if stay {
		change = procPowerSetRequest
	}
	if done, _, err := change.Call(p.request, powerRequestSystemRequired); done == 0 {
		return fmt.Errorf("change the power request: %w", err)
	}
	return nil
}

func (p *windowsPower) PluggedIn() bool {
	var status struct {
		acLine, batteryFlag, batteryPercent, saver byte
		lifeTime, fullLifeTime                     uint32
	}
	done, _, _ := procGetPowerStatus.Call(uintptr(unsafe.Pointer(&status)))
	return done == 0 || status.acLine != powerOnBattery
}
