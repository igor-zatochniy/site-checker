//go:build !windows

package sitechecker

// newComputerPower returns nil where the program cannot keep the computer
// awake.
func newComputerPower() computerPower {
	return nil
}
