//go:build linux

package runtimeprobe

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func platformRefineProcess(process Process) (Process, error) {
	path := filepath.Join(
		"/proc",
		strconv.FormatUint(process.Identity.PID, 10),
		"stat",
	)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
		return Process{}, fmt.Errorf("%w: %w", ErrProcessNotFound, err)
	}
	if err != nil {
		return Process{}, err
	}
	line := strings.TrimSpace(string(data))
	closeParen := strings.LastIndexByte(line, ')')
	if closeParen < 0 || closeParen+2 >= len(line) {
		return Process{}, errors.New("malformed Linux process stat")
	}
	fields := strings.Fields(line[closeParen+2:])
	const startTimeIndex = 19
	if len(fields) <= startTimeIndex {
		return Process{}, errors.New("Linux process stat has no start time")
	}
	token, err := strconv.ParseUint(fields[startTimeIndex], 10, 64)
	if err != nil {
		return Process{}, err
	}
	process.Identity.token = token
	return process, nil
}

func platformReadExecutable(pid uint64) (string, error) {
	directory := filepath.Join("/proc", strconv.FormatUint(pid, 10))
	link := filepath.Join(directory, "exe")
	path, err := os.Readlink(link)
	if err != nil {
		return "", err
	}
	original, marked := strings.CutSuffix(path, " (deleted)")
	if !marked {
		return path, nil
	}
	// A container's executable may be visible only under the process's own root.
	named, err := os.Lstat(filepath.Join(directory, "root", path))
	if errors.Is(err, os.ErrNotExist) {
		return original, nil
	}
	if err != nil {
		return "", err
	}
	running, err := os.Stat(link)
	if err != nil {
		return "", err
	}
	// If the name still refers to the running file, " (deleted)" is literal.
	if os.SameFile(named, running) {
		return path, nil
	}
	return original, nil
}
