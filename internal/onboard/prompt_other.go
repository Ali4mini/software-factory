//go:build !linux

package onboard

import (
	"os"
	"os/exec"
)

func readHiddenLine(f *os.File) (string, error) {
	if f == nil {
		return "", os.ErrInvalid
	}
	// Best-effort stty -echo on non-Linux Unix systems when connected to a terminal.
	if info, err := f.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
		_ = exec.Command("stty", "-echo").Run()
		defer func() {
			_ = exec.Command("stty", "echo").Run()
		}()
	}
	return readLineFromReader(f)
}
