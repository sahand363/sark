// Package procx starts commands in their own process group and kills the
// whole group, on Unix (setpgid + kill(-pid)) and on Windows (a new process
// group + taskkill /T).
package procx

import (
	"os/exec"
	"runtime"
)

// Shell returns the command line that runs a shell command string on this
// OS: /bin/sh -c on Unix, cmd.exe /C on Windows (PowerShell when
// powershell is true).
func Shell(command string, powershell bool) (string, []string) {
	if runtime.GOOS == "windows" {
		if powershell {
			return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", command}
		}
		return "cmd.exe", []string{"/D", "/S", "/C", command}
	}
	return "/bin/sh", []string{"-c", command}
}

// Group makes cmd start in a new process group (call before Start).
func Group(cmd *exec.Cmd) { group(cmd) }

// Kill kills the process group led by pid (hard).
func Kill(pid int) error { return kill(pid, true) }

// Term asks the process group led by pid to stop (SIGTERM on Unix; on
// Windows the same as Kill).
func Term(pid int) error { return kill(pid, false) }
