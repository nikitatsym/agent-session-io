package omp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	sessionio "github.com/nikitatsym/agent-session-io"
)

func TestReadResolvesParentsAgainForAKeptSelector(t *testing.T) {
	root := t.TempDir()
	header := func(id string) string { return `{"type":"session","version":3,"id":"` + id + `"}` + "\n" }
	parent, duplicate := "sessions/a/tree/Child.jsonl", "sessions/b/copy.jsonl"
	writeFixture(t, root, "sessions/a/tree.jsonl", header("tree"))
	writeFixture(t, root, "sessions/a/tree/Child/Child.Leaf.jsonl", `{"type":"session","version":3,"id":"leaf","parentSession":"`+parent+`"}`+"\n")
	adapter := fixtureAdapter(t, root)
	var leaf sessionio.SessionRef
	for _, ref := range sessions(t, adapter) {
		if ref.NativeID == "leaf" {
			leaf = ref
		}
	}
	revision := leaf.DiscoveryRevision
	for _, step := range []struct {
		name            string
		change          func()
		target          string
		unique, changed bool
	}{
		{"nothing changes", func() {}, parent, false, false},
		{"parent header is incomplete", func() { writeFixture(t, root, parent, strings.TrimSpace(header("child"))) }, parent, false, false},
		{"parent appears", func() { writeFixture(t, root, parent, header("child")) }, "child", true, true},
		{"parent grows", func() {
			writeFixture(t, root, parent, header("child")+`{"type":"custom","id":"e","parentId":null}`+"\n")
		}, "child", true, false},
		{"copy appears", func() { writeFixture(t, root, duplicate, header("child")) }, "child", false, true},
		{"copy gets another ID", func() { writeFixture(t, root, duplicate, header("replacement")) }, "child", true, true},
		{"parent is replaced", func() { writeFixture(t, root, parent, header("replacement")) }, "replacement", false, true},
		{"copy disappears", func() { removeFixture(t, root, duplicate) }, "replacement", true, true},
		{"parent disappears", func() { removeFixture(t, root, parent) }, parent, false, true},
	} {
		step.change()
		kept, fresh := items(t, adapter, leaf), items(t, fixtureAdapter(t, root), leaf)
		if !reflect.DeepEqual(kept, fresh) {
			t.Errorf("%s: read = %+v, want %+v as from a new adapter", step.name, kept, fresh)
		}
		unique := false
		for _, relation := range kept[0].Relations {
			unique = unique || relation.Kind == sessionio.RelationKindBranchParent
		}
		session := kept[0].Session
		if target := session.Native.Relationships[0].TargetNativeID; target != step.target || unique != step.unique {
			t.Errorf("%s: parent = %s, unique %t, want %s, unique %t", step.name, target, unique, step.target, step.unique)
		}
		if changed := session.DiscoveryRevision != revision; changed != step.changed {
			t.Errorf("%s: revision changed = %t, want %t", step.name, changed, step.changed)
		}
		revision = session.DiscoveryRevision
	}
}

func TestReadIgnoresTranscriptsDeletedAfterDiscovery(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "sessions/a/kept.jsonl", `{"type":"session","version":3,"id":"kept"}`+"\n")
	known, err := fixtureAdapter(t, root).refreshLineage(context.Background(), []string{"sessions/a/deleted.jsonl", "sessions/a/kept.jsonl"})
	if err != nil || len(known.transcripts) != 1 || len(known.sessions["kept"]) != 1 {
		t.Fatalf("lineage = %+v, %v, want only kept", known, err)
	}
}

func TestFailedCloseAfterTheHeaderIsAnError(t *testing.T) {
	read := fmt.Errorf("observe record 1: %w", errHeaderRead)
	if !onlyHeaderRead(read) || onlyHeaderRead(errors.Join(read, os.ErrClosed)) || onlyHeaderRead(os.ErrClosed) {
		t.Fatal("only the header signal without a close error ends the read successfully")
	}
}

func TestNestedControlParentAndSharedArtifacts(t *testing.T) {
	root := t.TempDir()
	parent := `{"type":"session","version":3,"id":"parent"}` + "\n"
	child := `{"type":"session","version":3,"id":"child","parentSession":"sessions/a/parent.jsonl"}` + "\n" + `{"type":"message","id":"u","parentId":null,"message":{"role":"user","content":"artifact://2 and agent://Peer"}}` + "\n"
	writeFixture(t, root, "sessions/a/parent.jsonl", parent)
	writeFixture(t, root, "sessions/a/parent/child.jsonl", child)
	writeFixture(t, root, "sessions/a/parent/2.bash.log", "shared full output")
	writeFixture(t, root, "sessions/a/parent/Peer.md", "agent output")
	writeFixture(t, root, "sessions/a/parent/Peer.json", `{"native":"output"}`)
	adapter := fixtureAdapter(t, root)
	refs := sessions(t, adapter)
	var childRef sessionio.SessionRef
	for _, ref := range refs {
		if ref.NativeID == "child" {
			childRef = ref
		}
	}
	if len(childRef.Native.Relationships) != 2 {
		t.Fatalf("child topology = %+v", childRef.Native)
	}
	for _, hint := range childRef.Native.Relationships {
		if hint.TargetNativeID != "parent" {
			t.Fatal("path lineage not resolved to observed identity")
		}
	}
	read := items(t, adapter, childRef)
	external := 0
	branch := 0
	for _, item := range read {
		if item.Observation.NativeKind == "artifact" || item.Observation.NativeKind == "agent_output" {
			external++
			if path.Dir(item.Observation.Locator.File.Path) != "sessions/a/parent" {
				t.Fatal("shared artifact provenance lost")
			}
		}
		for _, relation := range item.Relations {
			if relation.Kind == sessionio.RelationKindBranchParent {
				branch++
			}
		}
	}
	if external != 3 || branch != 1 {
		t.Fatalf("external=%d branch=%d", external, branch)
	}
	if err := os.WriteFile(filepath.Join(root, "sessions/a/parent/2.bash.log"), []byte("changed shared full output"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, ref := range sessions(t, adapter) {
		if ref.NativeID == "child" && ref.DiscoveryRevision == childRef.DiscoveryRevision {
			t.Fatal("shared artifact edit did not invalidate child freshness")
		}
	}
}
