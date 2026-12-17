//go:build windows

package cli

import (
	"os"
	"syscall"
)

// attachConsole: the release sark.exe is a GUI program (no black window when
// double-clicked), so when it runs from cmd/PowerShell with a command it
// borrows the parent's console for its output.
func attachConsole() {
	k := syscall.NewLazyDLL("kernel32.dll").NewProc("AttachConsole")
	const attachParent = ^uintptr(0) // ATTACH_PARENT_PROCESS (-1)
	if r, _, _ := k.Call(attachParent); r == 0 {
		return
	}
	if f, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout, os.Stderr = f, f
	}
	if f, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = f
	}
}
