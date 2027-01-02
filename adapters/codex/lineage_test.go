package codex

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"testing"

	sessionio "github.com/nikitatsym/agent-session-io"
)

func TestReadRefreshesForkParentWithoutRelisting(t *testing.T) {
	const (
		forkID      = "10000000-0000-4000-8000-000000000001"
		parentID    = "10000000-0000-4000-8000-000000000002"
		otherID     = "10000000-0000-4000-8000-000000000003"
		message     = `{"timestamp":"2026-07-24T00:00:01Z","type":"event_msg","payload":{"type":"user_message","message":"more"}}` + "\n"
		interrupted = `{"timestamp":"2026-07-24T00:00:01Z",` + "\n"
	)
	name := func(id string) string { return "rollout-2026-07-24T00-00-00-" + id + ".jsonl" }
	header := func(id, parent string) string {
		return fmt.Sprintf(`{"timestamp":"2026-07-24T00:00:00Z","type":"session_meta","payload":{"id":%q,"session_id":%[1]q,"forked_from_id":%q}}`+"\n", id, parent)
	}
	home := t.TempDir()
	write := func(active bool, id, data string) string {
		return writeRollout(t, home, active, name(id), []byte(data))
	}
	remove := func(path string) {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	write(true, forkID, header(forkID, parentID))
	adapter := newFixtureAdapter(t, home)
	fork := collectSessions(t, adapter)[0]
	revision := fork.DiscoveryRevision
	var original, copied string
	type outcome struct{ linked, revisionChanged bool }
	for _, step := range []struct {
		name   string
		change func()
		want   outcome
	}{
		{"nothing changes", func() {}, outcome{false, false}},
		{"parent header is incomplete", func() { original = write(true, parentID, `{"timestamp"`) }, outcome{false, false}},
		{"parent appears", func() { write(true, parentID, header(parentID, "")) }, outcome{true, true}},
		{"parent grows", func() { write(true, parentID, header(parentID, "")+message) }, outcome{true, false}},
		{"parent is damaged after its header", func() { write(true, parentID, header(parentID, "")+interrupted) }, outcome{true, false}},
		{"compressed copy appears", func() {
			copied = writeCompressedRollout(t, home, false, name(parentID)+".zst", []byte(header(parentID, "")))
		}, outcome{false, true}},
		{"original gets another ID", func() { write(true, parentID, header(otherID, "")) }, outcome{true, true}},
		{"copy disappears", func() { remove(copied) }, outcome{false, true}},
		{"original gets its ID back", func() { write(true, parentID, header(parentID, "")) }, outcome{true, true}},
		{"original disappears", func() { remove(original) }, outcome{false, true}},
	} {
		step.change()
		read := collectReadItems(t, adapter, fork)
		if want := collectReadItems(t, newFixtureAdapter(t, home), fork); !reflect.DeepEqual(read, want) {
			t.Errorf("%s: reused adapter read %+v, fresh adapter read %+v", step.name, read, want)
		}
		got := outcome{
			linked: slices.ContainsFunc(read[0].Relations, func(relation sessionio.Relation) bool {
				return relation.Kind == sessionio.RelationKindBranchParent
			}),
			revisionChanged: read[0].Session.DiscoveryRevision != revision,
		}
		if got != step.want {
			t.Errorf("%s: %+v, want %+v", step.name, got, step.want)
		}
		revision = read[0].Session.DiscoveryRevision
	}
}
