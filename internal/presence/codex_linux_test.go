package presence

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/runtimeprobe"
)

const programArgument = "wait-for-stdin-eof"

// The copy started by startProgram gets EOF on stdin if the test process dies.
func TestMain(m *testing.M) {
	if len(os.Args) != 2 || os.Args[1] != programArgument {
		os.Exit(m.Run())
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func TestCodexReportsPSFailureAtEachRecheck(t *testing.T) {
	home := t.TempDir()
	session := fixtureCodexFileSession(home)
	rollout := filepath.Join(home, "sessions", "one.jsonl")
	pid := startProgram(t, filepath.Join(t.TempDir(), "codex"))

	for _, test := range []struct {
		name   string
		failed int
	}{
		{name: "no failure"},
		{name: "process before file inspection", failed: 1},
		{name: "file owner", failed: 2},
		{name: "process after file inspection", failed: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			writeExecutable(t, filepath.Join(directory, "ps"), fmt.Sprintf(`#!/bin/sh
if [ "$1" = -p ]; then
	echo >> "$0.rechecks"
	[ "$(wc -l < "$0.rechecks")" -eq %d ] && { echo broken >&2; exit 1; }
fi
echo '%d %d Sat Jul 25 10:11:12 2026 codex'
`, test.failed, os.Getuid(), pid))
			writeExecutable(t, filepath.Join(directory, "lsof"), fmt.Sprintf(
				"#!/bin/sh\nprintf 'p%d\\nn%%s\\n' '%s'\n", pid, rollout,
			))
			t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))
			inspector, err := runtimeprobe.NewInspector()
			if err != nil {
				t.Fatal(err)
			}

			result := inspectCodexProvider(t, home, inspector, session)
			exact := result.Status.Capabilities[0]
			if test.failed == 0 {
				if exact.Support != sessionio.PresenceSupportSupported ||
					len(result.Processes) != 1 || len(result.Processes[0].Claims) != 1 {
					t.Fatalf("status = %#v, processes = %#v", exact, result.Processes)
				}
				return
			}
			if exact.Support != sessionio.PresenceSupportUnavailable ||
				!strings.Contains(exact.Detail, "broken") ||
				!strings.Contains(exact.Detail, strconv.Itoa(pid)) {
				t.Fatalf("status = %#v, want the PID and the ps message", exact)
			}
			for _, process := range result.Processes {
				if process.Reason == sessionio.PresenceReasonNoSessionIdentity {
					t.Fatalf("process = %#v, want no negative answer", process)
				}
			}
		})
	}
}

// A successful /proc/<pid>/exe lookup overrides the name from ps.
func startProgram(t *testing.T, path string, open ...*os.File) int {
	t.Helper()
	program, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, path, string(program))
	command := exec.Command(path, programArgument)
	command.ExtraFiles = open
	if _, err := command.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := command.Process.Kill(); err != nil {
			t.Error(err)
		}
		if err := command.Wait(); err == nil || err.Error() != "signal: killed" {
			t.Errorf("command.Wait() = %v, want signal: killed", err)
		}
	})
	return command.Process.Pid
}

func writeExecutable(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}
