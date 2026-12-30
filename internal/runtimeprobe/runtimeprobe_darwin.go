//go:build darwin

package runtimeprobe

import (
	"errors"
	"fmt"
	"time"

	"golang.org/x/sys/unix"
)

var platformReadExecutable func(uint64) (string, error)

func platformRefineProcess(process Process) (Process, error) {
	if process.Identity.PID > uint64(^uint32(0)>>1) {
		return Process{}, ErrProcessNotFound
	}
	// SysctlKinfoProc reports EIO for both an empty reply (exited PID) and a malformed size.
	replies, err := unix.SysctlKinfoProcSlice(
		"kern.proc.pid",
		int(process.Identity.PID),
	)
	if errors.Is(err, unix.ESRCH) {
		return Process{}, fmt.Errorf("%w: %w", ErrProcessNotFound, err)
	}
	if err != nil {
		return Process{}, err
	}
	if len(replies) == 0 {
		return Process{}, ErrProcessNotFound
	}
	info := &replies[0]
	if info.Proc.P_pid <= 0 ||
		uint64(info.Proc.P_pid) != process.Identity.PID {
		return Process{}, fmt.Errorf("%w: Darwin process identity changed", ErrProcessNotFound)
	}
	start := info.Proc.P_starttime
	process.Identity.StartedAt = time.Unix(
		start.Sec,
		int64(start.Usec)*int64(time.Microsecond),
	).UTC()
	process.Identity.token = uint64(start.Sec)*1_000_000 + uint64(start.Usec)
	return process, nil
}
