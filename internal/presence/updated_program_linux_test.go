package presence

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/nikitatsym/agent-session-io/internal/runtimeprobe"
)

func TestProgramUpdatePreservesSessionClaim(t *testing.T) {
	updates := map[string]func(t *testing.T, program string){
		"deleted": removeProgram,
		"replaced": func(t *testing.T, program string) {
			writeExecutable(t, program+".new", "updated")
			if err := os.Rename(program+".new", program); err != nil {
				t.Fatal(err)
			}
		},
		"hard link remains": func(t *testing.T, program string) {
			if err := os.Link(program, program+".stored"); err != nil {
				t.Fatal(err)
			}
			removeProgram(t, program)
		},
	}
	for harness, inspect := range map[string]func(*testing.T, func(*testing.T, string)) (int, ProviderResult){
		"codex": func(t *testing.T, update func(*testing.T, string)) (int, ProviderResult) {
			return inspectLiveCodex(t, "codex", update)
		},
		"claude": inspectLiveClaude,
	} {
		for name, update := range updates {
			t.Run(harness+" "+name, func(t *testing.T) {
				pid, result := inspect(t, update)
				process := findProcess(result, pid)
				if process == nil || len(process.Claims) != 1 ||
					process.Claims[0].NativeSessionID != "native-1" {
					t.Fatalf("status = %#v, process = %#v", result.Status, process)
				}
			})
		}
	}
}

func TestLiteralDeletedSuffixPreventsCodexMatch(t *testing.T) {
	for name, update := range map[string]func(*testing.T, string){
		"present": func(*testing.T, string) {},
		"deleted": removeProgram,
	} {
		t.Run(name, func(t *testing.T) {
			pid, result := inspectLiveCodex(t, "codex (deleted)", update)
			if process := findProcess(result, pid); process != nil {
				t.Fatalf("process = %#v, want it ignored", process)
			}
		})
	}
}

func inspectLiveCodex(
	t *testing.T,
	name string,
	update func(*testing.T, string),
) (int, ProviderResult) {
	t.Helper()
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	rollout, err := os.Create(filepath.Join(home, "sessions", "one.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	program := filepath.Join(t.TempDir(), name)
	pid := startProgram(t, program, rollout)
	if err := rollout.Close(); err != nil {
		t.Fatal(err)
	}
	update(t, program)
	return pid, inspectCodexProvider(t, home, nil, fixtureCodexFileSession(home))
}

func inspectLiveClaude(t *testing.T, update func(*testing.T, string)) (int, ProviderResult) {
	t.Helper()
	root, versions := t.TempDir(), t.TempDir()
	program := filepath.Join(versions, "2.1.220")
	pid := startProgram(t, program)
	inspector, err := runtimeprobe.NewInspector()
	if err != nil {
		t.Fatal(err)
	}
	process, err := inspector.Process(context.Background(), uint64(pid))
	if err != nil {
		t.Fatal(err)
	}
	writeClaudeRegistryFixture(
		t, makeClaudeRegistryDir(t, root), uint64(pid), "native-1", process.Identity.StartedAt,
	)
	update(t, program)
	return pid, inspectClaudeProvider(t, ClaudeProviderConfig{
		ConfigDir:       root,
		ExecutableRoots: []string{versions},
		Inspector:       inspector,
	})
}

func findProcess(result ProviderResult, pid int) *ProcessObservation {
	for index := range result.Processes {
		if result.Processes[index].Process.PID == uint64(pid) {
			return &result.Processes[index]
		}
	}
	return nil
}

func removeProgram(t *testing.T, program string) {
	t.Helper()
	if err := os.Remove(program); err != nil {
		t.Fatal(err)
	}
}
