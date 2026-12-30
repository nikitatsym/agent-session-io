//go:build darwin || linux

package runtimeprobe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeScript(t *testing.T, path string, script string) {
	t.Helper()
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func inspectorWithLsof(t *testing.T, script string) *unixInspector {
	t.Helper()
	path := filepath.Join(t.TempDir(), "lsof")
	writeScript(t, path, script)
	return &unixInspector{lsofPath: path}
}

// Even with a fake ps, the kernel must recognize the PID.
func inspectorWithoutLinks(t *testing.T, comm string, psEnd string, lsof string) *unixInspector {
	t.Helper()
	inspector := inspectorWithLsof(t, lsof)
	inspector.uid = uint64(os.Getuid())
	inspector.psPath = filepath.Join(t.TempDir(), "ps")
	writeScript(t, inspector.psPath, fmt.Sprintf(
		`[ -e "$0.ran" ] && { %s; }; : > "$0.ran"; echo '%d %d Sat Jul 25 10:11:12 2026 %s'`,
		psEnd, os.Getuid(), os.Getpid(), comm,
	))
	return inspector
}

func TestProcessReportsMissingPathForLivePID(t *testing.T) {
	const answer = `printf 'p42\nftxt\nn/versions/2.1.220\n'`
	for name, lsof := range map[string]string{
		"exit 1 after a path": answer + "; exit 1",
		"exit 1":              "exit 1",
		"no path":             "echo p42",
	} {
		t.Run(name, func(t *testing.T) {
			process, err := inspectorWithoutLinks(t, "2.1.220", ":", lsof).
				Process(context.Background(), uint64(os.Getpid()))
			if err != nil {
				t.Fatal(err)
			}
			if process.ExecutablePath != "" || process.ExecutablePathErr == nil {
				t.Fatalf("path = %q, error = %v", process.ExecutablePath, process.ExecutablePathErr)
			}
		})
	}
}

func TestProcessDistinguishesExitFromPSFailure(t *testing.T) {
	for _, test := range []struct {
		name   string
		psEnd  string
		exited bool
	}{
		{name: "exited", psEnd: "exit 1", exited: true},
		{name: "ps failed", psEnd: "echo broken >&2; exit 1"},
		{name: "ps killed", psEnd: "kill -9 $$"},
	} {
		t.Run(test.name, func(t *testing.T) {
			_, err := inspectorWithoutLinks(t, "2.1.220", test.psEnd, "exit 1").
				Process(context.Background(), uint64(os.Getpid()))
			if err == nil || errors.Is(err, ErrProcessNotFound) != test.exited {
				t.Fatalf("error = %v, want exited = %t", err, test.exited)
			}
			if strings.Contains(test.psEnd, "broken") && !strings.Contains(err.Error(), "broken") {
				t.Fatalf("error = %v, want the ps message", err)
			}
		})
	}
}

func TestOwnerRecheckReportsPSFailures(t *testing.T) {
	const address = "127.0.0.1:8080"
	path := canonicalUnixPath(filepath.Join(t.TempDir(), "open.jsonl"))
	answer := func(uid, pid int) string {
		return fmt.Sprintf("echo '%d %d Sat Jul 25 10:11:12 2026 /bin/codex'; exit 0", uid, pid)
	}
	for _, inspection := range []struct {
		name   string
		field  string
		owners func(*unixInspector) (int, error)
	}{
		{"file", path, func(inspector *unixInspector) (int, error) {
			uses, err := inspector.FileUses(context.Background(), []string{path})
			return len(uses), err
		}},
		{"listener", address, func(inspector *unixInspector) (int, error) {
			listeners, err := inspector.LoopbackListeners(context.Background())
			return len(listeners), err
		}},
	} {
		for _, test := range []struct {
			name    string
			psEnd   string
			owners  int
			failure string
		}{
			{name: "unchanged", psEnd: ":", owners: 1},
			{name: "exited", psEnd: "exit 1"},
			{name: "another user", psEnd: answer(os.Getuid()+1, os.Getpid())},
			{name: "another process", psEnd: answer(os.Getuid(), os.Getppid())},
			{name: "ps failed", psEnd: "echo broken >&2; exit 1", failure: "broken"},
		} {
			t.Run(inspection.name+" "+test.name, func(t *testing.T) {
				owners, err := inspection.owners(inspectorWithoutLinks(
					t, "/bin/codex", test.psEnd,
					fmt.Sprintf(`printf 'p%d\nn%%s\n' '%s'`, os.Getpid(), inspection.field),
				))
				if owners != test.owners || (err != nil) != (test.failure != "") {
					t.Fatalf("owners = %d, error = %v", owners, err)
				}
				if err != nil && (!strings.Contains(err.Error(), test.failure) ||
					!strings.Contains(err.Error(), strconv.Itoa(os.Getpid()))) {
					t.Fatalf("error = %v, want the PID and the ps message", err)
				}
			})
		}
	}
}

func TestExitedProcessHasNoIdentity(t *testing.T) {
	command := exec.Command("true")
	if err := command.Run(); err != nil {
		t.Fatal(err)
	}
	pid := uint64(command.ProcessState.Pid())
	_, err := platformRefineProcess(Process{Identity: ProcessIdentity{PID: pid}})
	if !errors.Is(err, ErrProcessNotFound) {
		t.Fatalf("error = %v, want %v", err, ErrProcessNotFound)
	}
}

func TestProcessKeepsPathFromPS(t *testing.T) {
	const path = "/versions/2.1.220"
	inspector := inspectorWithoutLinks(t, path, ":", `: > "$0.ran"`)
	process, err := inspector.Process(context.Background(), uint64(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	if process.ExecutablePath != path || process.Executable != "2.1.220" {
		t.Fatalf("process = %#v", process)
	}
	if _, err := os.Stat(inspector.lsofPath + ".ran"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lsof was run for a known path: %v", err)
	}
}

func TestFileOwnersSeparateMountWarningsFromFailures(t *testing.T) {
	const (
		linuxWarning = "lsof: WARNING: can't stat() nsfs file system /run/docker/netns/default\n" +
			"      Output information may be incomplete.\n"
		darwinWarning = "lsof: WARNING: can't stat() smbfs file system /Volumes/a b\n" +
			"      Output information may be incomplete.\n" +
			"      assuming \"dev=2f00001a\" from mount table\n"
		failure = "lsof: status error on /gone: No such file or directory\n"
	)
	path := canonicalUnixPath(filepath.Join(t.TempDir(), "open.jsonl"))
	for _, test := range []struct {
		name    string
		stderr  string
		failure string
	}{
		{name: "silent"},
		{name: "mount warnings", stderr: linuxWarning + darwinWarning},
		{name: "many mount warnings", stderr: strings.Repeat(linuxWarning, 1000)},
		{name: "failure among warnings", stderr: linuxWarning + failure + linuxWarning, failure: failure},
		{name: "unknown warning", stderr: "lsof: WARNING: compiled for another kernel\n", failure: "another kernel"},
	} {
		t.Run(test.name, func(t *testing.T) {
			stderr := filepath.Join(t.TempDir(), "stderr")
			if err := os.WriteFile(stderr, []byte(test.stderr), 0o600); err != nil {
				t.Fatal(err)
			}
			owners, err := inspectorWithLsof(t, fmt.Sprintf(
				`printf 'p42\nn%%s\n' '%s'; cat '%s' >&2; exit 1`, path, stderr,
			)).lsofFileOwners(context.Background(), []string{path, path + ".closed"})
			if test.failure == "" {
				if err != nil || len(owners[path]) != 1 || owners[path][0] != 42 {
					t.Fatalf("owners = %v, error = %v", owners, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), strings.TrimSpace(test.failure)) ||
				strings.Contains(err.Error(), "can't stat()") {
				t.Fatalf("owners = %v, error = %v, want only %q", owners, err, test.failure)
			}
		})
	}
}

func TestFileOwnersRejectTruncatedOutput(t *testing.T) {
	path := canonicalUnixPath(filepath.Join(t.TempDir(), "open.jsonl"))
	for name, closed := range map[string]string{
		"stdout": "2>/dev/null",
		"stderr": ">/dev/null",
	} {
		// Only the stream under test should stay open past WaitDelay.
		inspector := inspectorWithLsof(t, fmt.Sprintf(
			`printf 'p42\nn%%s\n' '%s'; while [ -e "$0" ]; do sleep 0.1; done %s & exit 1`,
			path, closed,
		))
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			owners, err := inspector.lsofFileOwners(context.Background(), []string{path})
			if !errors.Is(err, exec.ErrWaitDelay) {
				t.Fatalf("owners = %v, error = %v, want %v", owners, err, exec.ErrWaitDelay)
			}
		})
	}
}

func TestFileUsesRejectsRelativeLsofPath(t *testing.T) {
	psPath, err := exec.LookPath("ps")
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	t.Chdir(directory)
	if err := os.Mkdir("bin", 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, filepath.Join("bin", "lsof"), `: > "$0.ran"`)
	t.Setenv("PATH", "bin"+string(os.PathListSeparator)+filepath.Dir(psPath))

	inspector, err := NewInspector()
	if err != nil {
		t.Fatal(err)
	}
	_, err = inspector.FileUses(
		context.Background(),
		[]string{filepath.Join(directory, "session.jsonl")},
	)
	if !errors.Is(err, ErrFileUseUnavailable) || !errors.Is(err, exec.ErrDot) {
		t.Errorf("error = %v, want the rejected lookup", err)
	}
	if _, err := os.Stat(filepath.Join("bin", "lsof.ran")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the rejected lsof was run: %v", err)
	}
}

func TestLsofExecutablePathDiscardsOutputOnFailure(t *testing.T) {
	const answer = `printf 'p42\nftxt\nn/versions/2.1.220\n'`
	for _, test := range []struct {
		name   string
		script string
		path   string
		failed bool
	}{
		{name: "complete", script: answer, path: "/versions/2.1.220"},
		{name: "exit 1", script: answer + "; exit 1", failed: true},
		{name: "exit 1 with stderr", script: answer + "; echo broken >&2; exit 1", failed: true},
		{name: "killed", script: answer + "; kill -9 $$", failed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			path, err := inspectorWithLsof(t, test.script).
				lsofExecutablePath(context.Background(), 42)
			if path != test.path || (err != nil) != test.failed {
				t.Fatalf("path = %q, error = %v", path, err)
			}
		})
	}
}

// The child holds the pipes open until test cleanup removes the script.
const hangingLsof = `printf 'p42\nn/versions/2.1.220\n'; while [ -e "$0" ]; do sleep 0.1; done & wait`

func TestLsofTimeoutReleasesPipeReaders(t *testing.T) {
	inspector := inspectorWithLsof(t, hangingLsof)
	goroutines, files := runtime.NumGoroutine(), openFiles(t)
	for range 3 {
		ctx := withLsofDeadline(context.Background(), time.Now().Add(200*time.Millisecond))
		if _, err := inspector.lsofExecutablePath(ctx, 42); !errors.Is(err, errLsofTimeout) {
			t.Fatalf("error = %v, want the timeout", err)
		}
	}
	patience := time.Now().Add(lsofPipeDelay + 4*time.Second)
	for runtime.NumGoroutine() > goroutines || openFiles(t) > files {
		if time.Now().After(patience) {
			t.Fatalf(
				"goroutines %d -> %d, open files %d -> %d",
				goroutines, runtime.NumGoroutine(), files, openFiles(t),
			)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func openFiles(t *testing.T) int {
	t.Helper()
	directory, err := os.Open("/dev/fd")
	if err != nil {
		t.Fatal(err)
	}
	defer directory.Close()
	names, err := directory.Readdirnames(-1)
	if err != nil {
		t.Fatal(err)
	}
	return len(names)
}

func TestLsofWaitHonorsSharedDeadline(t *testing.T) {
	inspector := inspectorWithLsof(t, hangingLsof)
	ctx := withLsofDeadline(context.Background(), time.Now().Add(300*time.Millisecond))
	type answer struct {
		path string
		err  error
	}
	const runs = 2
	answers := make(chan answer, runs)
	go func() {
		for range runs {
			path, err := inspector.lsofExecutablePath(ctx, 42)
			answers <- answer{path: path, err: err}
		}
	}()
	patience := time.After(5 * time.Second)
	for range runs {
		select {
		case got := <-answers:
			if got.path != "" || !errors.Is(got.err, errLsofTimeout) {
				t.Fatalf("path = %q, error = %v", got.path, got.err)
			}
		case <-patience:
			t.Fatal("still waiting for lsof")
		}
	}
}

func TestLsofPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := inspectorWithLsof(t, "exit 1").lsofExecutablePath(ctx, 42)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want the cancellation", err)
	}
}

func TestParsePSProcessesFiltersUserAndPreservesStartIdentity(t *testing.T) {
	processes, err := parsePSProcesses([]byte(
		"501 42 Sat Jul 25 10:11:12 2026 /usr/local/bin/claude\n"+
			"502 43 Sat Jul 25 10:11:13 2026 /usr/local/bin/codex\n",
	), 501)
	if err != nil {
		t.Fatal(err)
	}
	if len(processes) != 1 ||
		processes[0].Identity.PID != 42 ||
		processes[0].Identity.StartedAt.Format("2006-01-02T15:04:05Z07:00") !=
			"2026-07-25T10:11:12Z" ||
		processes[0].Executable != "claude" ||
		processes[0].ExecutablePath != "/usr/local/bin/claude" {
		t.Fatalf("unexpected processes: %#v", processes)
	}
}

func TestParseLsofListenersKeepsOnlyNumericLoopback(t *testing.T) {
	listeners, err := parseLsofListeners([]byte(
		"p42\n" +
			"n127.0.0.1:8080\n" +
			"n*:8081\n" +
			"p43\n" +
			"n[::1]:9090\n" +
			"n10.0.0.1:9091\n",
	))
	if err != nil {
		t.Fatal(err)
	}
	if len(listeners) != 2 ||
		listeners[0].network != "tcp4" ||
		listeners[0].address.String() != "127.0.0.1:8080" ||
		listeners[1].network != "tcp6" ||
		listeners[1].address.String() != "[::1]:9090" {
		t.Fatalf("unexpected listeners: %#v", listeners)
	}
}
