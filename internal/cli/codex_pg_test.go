//go:build pgintegration

package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func forkMeta(id, parent string) string {
	return fmt.Sprintf(`{"timestamp":"2026-07-27T10:00:00Z","type":"session_meta","payload":{"id":%q,"forked_from_id":%q}}`, id, parent)
}

func TestCodexScanRereadsForksWhoseParentsChange(t *testing.T) {
	const (
		parent = "a0000000-0000-4000-8000-000000000031"
		fork   = "a0000000-0000-4000-8000-000000000032"
		plain  = "a0000000-0000-4000-8000-000000000033"
	)
	fixture := newScanFixture(t)
	original := filepath.Join(fixture.home, "sessions", "2026", "07", "27", "rollout-2026-07-27T10-00-00-"+parent+".jsonl")
	archived := filepath.Join(fixture.home, "archived_sessions", filepath.Base(original))
	write := func(path string) func() { return func() { fixture.write(path, sessionMeta(parent)) } }
	remove := func(path string) func() {
		return func() {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}
	}
	fixture.rollout(fork, forkMeta(fork, parent), userRecord(1, "forked"))
	fixture.rollout(plain, sessionMeta(plain))
	fixture.initialize()

	unresolved := []string{"branch_parent session_native " + parent}
	resolved := func(path string) []string {
		relative, err := filepath.Rel(fixture.home, path)
		if err != nil {
			t.Fatal(err)
		}
		return []string{"branch_parent session " + filepath.ToSlash(relative), unresolved[0]}
	}
	for _, step := range []struct {
		name         string
		change       func()
		read, reused int64
		want         []string
	}{
		{"parent missing", func() {}, 2, 0, unresolved},
		{"parent appears", write(original), 2, 1, resolved(original)},
		{"nothing changes", func() {}, 0, 3, resolved(original)},
		{"fork grows", func() { fixture.rollout(fork, forkMeta(fork, parent), userRecord(1, "forked"), userRecord(2, "more")) }, 1, 2, resolved(original)},
		{"parent grows", func() { fixture.write(original, sessionMeta(parent), userRecord(1, "more")) }, 1, 2, resolved(original)},
		{"archived copy makes parent ID ambiguous", write(archived), 2, 2, unresolved},
		{"only archived parent remains", remove(original), 1, 2, resolved(archived)},
		{"archived parent disappears", remove(archived), 1, 1, unresolved},
	} {
		step.change()
		record := fixture.scan()
		if got := fixture.parentRelations(fixture.home, record.Generation, fork); !slices.Equal(got, step.want) {
			t.Errorf("%s: parents = %q, want %q", step.name, got, step.want)
		}
		fixture.checkReuse(step.name, record, step.read, step.reused)
	}
}
