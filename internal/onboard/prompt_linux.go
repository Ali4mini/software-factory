//go:build linux

package onboard

import (
	"os"
	"syscall"
	"unsafe"
)

func readHiddenLine(f *os.File) (string, error) {
	if f == nil {
		return "", os.ErrInvalid
	}
	fd := f.Fd()
	var oldState syscall.Termios
	_, _, errno := syscall.Syscall6(
		syscall.SYS_IOCTL,
		fd,
		uintptr(syscall.TCGETS),
		uintptr(unsafe.Pointer(&oldState)),
		0, 0, 0,
	)
	if errno != 0 {
		// Not a TTY (e.g., piped input); read directly without echoing.
		return readLineFromReader(f)
	}

	newState := oldState
	newState.Lflag &^= syscall.ECHO
	newState.Lflag |= syscall.ICANON | syscall.ISIG
	_, _, _ = syscall.Syscall6(
		syscall.SYS_IOCTL,
		fd,
		uintptr(syscall.TCSETS),
		uintptr(unsafe.Pointer(&newState)),
		0, 0, 0,
	)
	defer func() {
		_, _, _ = syscall.Syscall6(
			syscall.SYS_IOCTL,
			fd,
			uintptr(syscall.TCSETS),
			uintptr(unsafe.Pointer(&oldState)),
			0, 0, 0,
		)
	}()

	return readLineFromReader(f)
}
