//go:build !windows

package app

import "syscall"

// groupAttr starts a command as the leader of its own process group.
func groupAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }

// termGroup asks every process in the group to stop.
func termGroup(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGTERM) }

// killGroup kills every process in the group.
func killGroup(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }

// groupExists asks the kernel whether any process of the group is left.
func groupExists(pgid int) bool { return syscall.Kill(-pgid, 0) == nil }
