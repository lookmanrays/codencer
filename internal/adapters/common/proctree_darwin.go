package common

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

const (
	kernProcPID = 1 // KERN_PROC_PID from sys/sysctl.h
	kernProcUID = 5 // KERN_PROC_UID from sys/sysctl.h
	procZombie  = 5 // SZOMB from sys/proc.h
)

func processTable() (map[int]processInfo, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc", kernProcUID, os.Geteuid())
	if err != nil {
		return nil, err
	}
	table := make(map[int]processInfo, len(procs))
	for _, proc := range procs {
		info := darwinProcess(proc)
		table[info.pid] = info
	}
	return table, nil
}

func readProcess(pid int) (processInfo, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc", kernProcPID, pid)
	if err != nil {
		// A query for a PID that exited can return an empty record.
		if err == unix.EIO && unix.Kill(pid, 0) == unix.ESRCH {
			return processInfo{}, syscall.ESRCH
		}
		return processInfo{}, err
	}
	if int(proc.Proc.P_pid) != pid {
		return processInfo{}, syscall.ESRCH
	}
	return darwinProcess(*proc), nil
}

func darwinProcess(proc unix.KinfoProc) processInfo {
	start := proc.Proc.P_starttime
	return processInfo{
		pid: int(proc.Proc.P_pid), parent: int(proc.Eproc.Ppid), group: int(proc.Eproc.Pgid),
		start: uint64(start.Sec)*1_000_000 + uint64(start.Usec), zombie: proc.Proc.P_stat == procZombie,
	}
}

func processHasMarker(pid int, marker string) (bool, error) {
	data, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return false, err
	}
	if len(data) < 4 {
		return false, fmt.Errorf("missing process arguments")
	}
	argc := binary.NativeEndian.Uint32(data)
	// The environment follows argc, the padded executable path, and argv.
	_, data, ok := bytes.Cut(data[4:], []byte{0})
	if !ok {
		return false, fmt.Errorf("missing process executable")
	}
	data = bytes.TrimLeft(data, "\x00")
	for range argc {
		_, data, ok = bytes.Cut(data, []byte{0})
		if !ok {
			return false, fmt.Errorf("missing process argument")
		}
	}
	return hasProcessMarker(data, marker), nil
}
