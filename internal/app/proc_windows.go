//go:build windows

package app

import (
	"os"
	"syscall"
)

// Windows has no process groups to signal, so raceproof stops the app's own
// process only; children it starts may outlive it. raceproof is built and
// tested on Linux and macOS, where AC2.3 holds.

const createNewProcessGroup = 0x00000200

func groupAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: createNewProcessGroup}
}

func termGroup(pid int) { killGroup(pid) }

func killGroup(pid int) {
	if p, err := os.FindProcess(pid); err == nil {
		_ = p.Kill()
	}
}

func groupExists(int) bool { return false }
