package common

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func processTable() (map[int]processInfo, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	table := make(map[int]processInfo)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !entry.IsDir() {
			continue
		}
		proc, err := readProcess(pid)
		if processDisappeared(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		table[pid] = proc
	}
	return table, nil
}

func readProcess(pid int) (processInfo, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return processInfo{}, err
	}
	// The command name is parenthesized and can itself contain spaces or ')' characters.
	end := bytes.LastIndexByte(data, ')')
	if end < 0 {
		return processInfo{}, fmt.Errorf("invalid process stat for %d", pid)
	}
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) <= 19 {
		return processInfo{}, fmt.Errorf("invalid process stat for %d", pid)
	}
	parent, pErr := strconv.Atoi(fields[1])
	group, gErr := strconv.Atoi(fields[2])
	start, sErr := strconv.ParseUint(fields[19], 10, 64)
	if pErr != nil || gErr != nil || sErr != nil {
		return processInfo{}, fmt.Errorf("invalid process identity for %d", pid)
	}
	return processInfo{pid: pid, parent: parent, group: group, start: start, zombie: fields[0] == "Z" || fields[0] == "X"}, nil
}

func processHasMarker(pid int, marker string) (bool, error) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	info, err := os.Stat(dir)
	if err != nil {
		return false, err
	}
	if int(info.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
		return false, nil
	}
	data, err := os.ReadFile(filepath.Join(dir, "environ"))
	if err != nil {
		return false, err
	}
	return hasProcessMarker(data, marker), nil
}
