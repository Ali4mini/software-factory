//go:build !linux

package onboard

import (
	"fmt"
	"os"
	"os/exec"
)

func readHiddenLine(f *os.File) (string, error) {
	if f == nil {
		return "", os.ErrInvalid
	}
	if info, err := f.Stat(); err == nil && (info.Mode()&os.ModeCharDevice) != 0 {
		disable := exec.Command("stty", "-echo")
		disable.Stdin = f
		if err := disable.Run(); err != nil {
			return "", fmt.Errorf("disable terminal echo for hidden token prompt: %w", err)
		}
		defer func() {
			restore := exec.Command("stty", "echo")
			restore.Stdin = f
			_ = restore.Run()
		}()
	}
	return readLineFromReader(f)
}
