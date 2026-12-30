package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"testing"
)

func TestReadFailureClosesRollout(t *testing.T) {
	// GC could close a leaked descriptor before we count it.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	const (
		forkName   = "rollout-2026-07-24T00-00-00-10000000-0000-4000-8000-000000000001.jsonl"
		brokenName = "rollout-2026-07-24T00-00-00-10000000-0000-4000-8000-000000000002.jsonl"
		fork       = `{"timestamp":"2026-07-24T00:00:00Z","type":"session_meta","payload":` +
			`{"id":"10000000-0000-4000-8000-000000000001",` +
			`"forked_from_id":"10000000-0000-4000-8000-000000000002"}}` + "\n"
	)
	for name, damage := range map[string]func(t *testing.T, home string){
		"missing header": func(t *testing.T, home string) {
			writeRollout(t, home, false, forkName, nil)
		},
		"malformed fork parent": func(t *testing.T, home string) {
			writeRollout(t, home, false, brokenName, []byte("not a rollout\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			rollout := writeRollout(t, home, false, forkName, []byte(fork))
			adapter := newFixtureAdapter(t, home)
			sessions := collectSessions(t, adapter)
			if len(sessions) != 1 {
				t.Fatalf("sessions = %#v", sessions)
			}
			damage(t, home)

			_, err := adapter.Read(context.Background(), sessions[0])
			assertReaderError(t, err, "read")
			if count := openDescriptors(t, rollout); count != 0 {
				t.Fatalf("%d descriptors of the rollout are still open", count)
			}
		})
	}
}

func openDescriptors(t *testing.T, path string) int {
	t.Helper()
	const directory = "/proc/self/fd"
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(directory, entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if target == path {
			count++
		}
	}
	return count
}
