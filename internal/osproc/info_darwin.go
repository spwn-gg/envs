//go:build darwin

package osproc

import (
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

// Kernel process states (sys/proc.h).
const (
	sStop = 4
	sZomb = 5
)

func infoOf(pid int) (procInfo, error) {
	kp, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return procInfo{}, fmt.Errorf("sysctl kern.proc.pid.%d: %w", pid, err)
	}
	if kp.Proc.P_pid != int32(pid) {
		return procInfo{}, fmt.Errorf("sysctl kern.proc.pid.%d: no such process", pid)
	}
	tv := kp.Proc.P_starttime
	return procInfo{
		start:   time.Unix(int64(tv.Sec), int64(tv.Usec)*1000),
		zombie:  kp.Proc.P_stat == sZomb,
		stopped: kp.Proc.P_stat == sStop,
	}, nil
}

// groupAlive asks the kernel for pgid's members and reports whether any is not a zombie.
func groupAlive(pgid int) (alive, ok bool) {
	kps, err := unix.SysctlKinfoProcSlice("kern.proc.pgrp", pgid)
	if err != nil {
		return false, false
	}
	for _, kp := range kps {
		if kp.Proc.P_stat != sZomb {
			return true, true
		}
	}
	return false, true
}
