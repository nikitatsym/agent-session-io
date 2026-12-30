package runtimeprobe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRosterReportsUnreadableProcess(t *testing.T) {
	inspector := &unixInspector{}
	current := Process{Identity: ProcessIdentity{PID: uint64(os.Getpid())}}
	exited := Process{Identity: ProcessIdentity{PID: 1 << 40}}

	processes, err := inspector.refineProcesses([]Process{exited, current})
	if err != nil || len(processes) != 1 {
		t.Fatalf("processes = %#v, error = %v", processes, err)
	}

	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &limit); err != nil {
		t.Fatal(err)
	}
	// Force /proc/<pid>/stat to fail while the process is still alive.
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &syscall.Rlimit{Max: limit.Max}); err != nil {
		t.Fatal(err)
	}
	processes, err = inspector.refineProcesses([]Process{current})
	if restoreErr := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &limit); restoreErr != nil {
		t.Fatal(restoreErr)
	}
	if !errors.Is(err, syscall.EMFILE) {
		t.Fatalf("processes = %#v, error = %v, want %v", processes, err, syscall.EMFILE)
	}
}

func TestFileOwnersReportPipeReadErrors(t *testing.T) {
	for name, descriptor := range map[string]int{"stdout": 1, "stderr": 2} {
		t.Run(name, func(t *testing.T) {
			// The shell's fd 1 may already point to the output file when readlink runs.
			inspector := inspectorWithLsof(t, fmt.Sprintf(
				`exec 3>&%d; readlink "/proc/$$/fd/3" > "$0.name"; mv "$0.name" "$0.pipe"
while [ -e "$0" ] && [ ! -e "$0.broken" ]; do sleep 0.01; done; exit 1`,
				descriptor,
			))
			failure := make(chan error, 1)
			go func() {
				_, err := inspector.lsofFileOwners(context.Background(), []string{"/open.jsonl"})
				failure <- err
			}()
			breakPipe(t, inspector.lsofPath+".pipe")
			if err := os.WriteFile(inspector.lsofPath+".broken", nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err := <-failure
			if !errors.Is(err, syscall.EISDIR) || errors.Is(err, exec.ErrWaitDelay) {
				t.Fatalf("error = %v, want only %v", err, syscall.EISDIR)
			}
		})
	}
}

func breakPipe(t *testing.T, nameFile string) {
	t.Helper()
	directory, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	pipe := readEnd(t, nameFile)
	// Keep the pipe registered with epoll so the writer's exit wakes the reader.
	original, err := syscall.Dup(pipe)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := syscall.Close(original); err != nil {
			t.Error(err)
		}
	})
	if err := syscall.Dup3(int(directory.Fd()), pipe, syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
}

func readEnd(t *testing.T, nameFile string) int {
	t.Helper()
	const descriptors = "/proc/self/fd"
	for patience := time.Now().Add(5 * time.Second); time.Now().Before(patience); time.Sleep(10 * time.Millisecond) {
		name, err := os.ReadFile(nameFile)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(descriptors)
		if err != nil {
			t.Fatal(err)
		}
		var found []string
		for _, entry := range entries {
			target, err := os.Readlink(filepath.Join(descriptors, entry.Name()))
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if target == strings.TrimSpace(string(name)) {
				found = append(found, entry.Name())
			}
		}
		// The parent can still hold both ends during startup.
		if len(found) != 1 {
			continue
		}
		descriptor, err := strconv.Atoi(found[0])
		if err != nil {
			t.Fatal(err)
		}
		return descriptor
	}
	t.Fatal("the read end of the pipe was not found")
	return -1
}
