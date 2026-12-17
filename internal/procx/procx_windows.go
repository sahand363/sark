//go:build windows

package procx

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

const createNewProcessGroup = 0x00000200
const createNoWindow = 0x08000000

func group(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNewProcessGroup | createNoWindow
	cmd.SysProcAttr.HideWindow = true
}

func kill(pid int, _ bool) error {
	// taskkill /T ends the whole tree (Windows has no process-group signal).
	k := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	k.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
	if err := k.Run(); err != nil {
		if p, e := os.FindProcess(pid); e == nil {
			return p.Kill()
		}
		return err
	}
	return nil
}
