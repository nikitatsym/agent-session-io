package omp

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	sessionio "github.com/nikitatsym/agent-session-io"
)

type listingCache struct {
	refs       map[string]sessionio.SessionRef
	stamps     map[string]string
	references map[string][]string
	retained   int
}

func (cache *listingCache) ListingCache(string) (sessionio.ListingCache, bool) { return cache, true }
func (cache *listingCache) Lookup(key, stamp string) (sessionio.SessionRef, []string, bool) {
	ref, found := cache.refs[key]
	if found && cache.stamps[key] == stamp {
		return ref, cache.references[key], true
	}
	return sessionio.SessionRef{}, nil, false
}
func (cache *listingCache) Retain(key, stamp string, ref sessionio.SessionRef, references []string) {
	cache.refs[key] = ref
	cache.stamps[key] = stamp
	cache.references[key] = references
	cache.retained++
}
func cachedAdapter(t *testing.T, root string) (*Adapter, *listingCache) {
	t.Helper()
	cache := &listingCache{refs: map[string]sessionio.SessionRef{}, stamps: map[string]string{}, references: map[string][]string{}}
	config := DefaultConfig()
	config.AgentDir = root
	config.Cache = cache
	adapter, err := New(config)
	if err != nil {
		t.Fatal(err)
	}
	return adapter, cache
}

func TestListingCachePreservesDatesAndInvalidatesExternalDependencies(t *testing.T) {
	root := t.TempDir()
	payload := "native binary"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	writeFixture(t, root, "blobs/"+hash, payload)
	writeFixture(t, root, "sessions/a/file.jsonl", `{"type":"session","version":3,"id":"cached","timestamp":"2026-10-01T00:00:00Z"}`+"\n"+fmt.Sprintf(`{"type":"message","id":"u","parentId":null,"timestamp":"2026-10-03T00:00:00Z","message":{"role":"user","timestamp":1790812800000,"content":[{"type":"image","data":"blob:sha256:%s"}]}}`+"\n", hash)+`{"type":"model_change","id":"model","parentId":"u","timestamp":"2026-10-03T23:00:00Z","model":"model"}`+"\n")
	adapter, cache := cachedAdapter(t, root)
	cold := sessions(t, adapter)
	warm := sessions(t, adapter)
	if !reflect.DeepEqual(cold, warm) || cache.retained != 1 {
		t.Fatalf("second listing = %+v, want %+v; cache writes = %d, want 1", warm, cold, cache.retained)
	}
	stream, err := adapter.Sessions(context.Background(), sessionio.SessionRequest{Sources: []sessionio.SourceID{cold[0].Occurrence.SourceID}})
	filtered := drain(t, stream, err)
	if !reflect.DeepEqual(cold, filtered) {
		t.Fatal("source filter changed dates")
	}
	if err := os.Remove(filepath.Join(root, "blobs", hash)); err != nil {
		t.Fatal(err)
	}
	missing := sessions(t, adapter)
	if missing[0].DiscoveryRevision == cold[0].DiscoveryRevision || missing[0].CreatedAt == nil || !missing[0].CreatedAt.Equal(*cold[0].CreatedAt) || !missing[0].LastMessageAt.Equal(*cold[0].LastMessageAt) {
		t.Fatal("external deletion did not invalidate cache independently of dates")
	}
	for _, item := range items(t, adapter, missing[0]) {
		if item.Observation.NativeKind == "blob" {
			t.Fatal("deleted blob fabricated")
		}
	}
}

func TestListingTracksOnlyReferencedPayloads(t *testing.T) {
	root := t.TempDir()
	payload := "native binary"
	blob := fmt.Sprintf("blobs/%x", sha256.Sum256([]byte(payload)))
	message := func(content string) string {
		return fmt.Sprintf(`{"type":"message","id":"u","parentId":null,"message":{"role":"user","content":%s}}`+"\n", content)
	}
	writeFixture(t, root, "sessions/a/image.jsonl", `{"type":"session","version":3,"id":"image"}`+"\n"+message(fmt.Sprintf(`[{"type":"image","data":"blob:sha256:%s"}]`, filepath.Base(blob))))
	writeFixture(t, root, "sessions/a/parent.jsonl", `{"type":"session","version":3,"id":"parent"}`+"\n")
	writeFixture(t, root, "sessions/a/parent/child.jsonl", `{"type":"session","version":3,"id":"child"}`+"\n"+message(`"artifact://2 and agent://Peer, not local://9.log"`)+
		toolResult("spill", "[Use local://4.log for the rest]", `{"meta":{"truncation":{"artifactId":"4"}}}`)+"\n")
	adapter, cache := cachedAdapter(t, root)
	before := sessions(t, adapter)

	touch := func(relative string) {
		later := time.Now().Add(time.Hour)
		if err := os.Chtimes(filepath.Join(root, relative), later, later); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(relative string) { removeFixture(t, root, relative) }
	for _, step := range []struct {
		name    string
		change  func()
		changed string
	}{
		{"unreferenced blob appears", func() { writeFixture(t, root, "blobs/"+strings.Repeat("a", 64), "other") }, ""},
		{"unreferenced artifact appears", func() { writeFixture(t, root, "sessions/a/parent/3.bash.log", "other") }, ""},
		{"blob appears", func() { writeFixture(t, root, blob, payload) }, "image"},
		{"blob modification time changes", func() { touch(blob) }, "image"},
		{"blob disappears", func() { remove(blob) }, "image"},
		{"artifact appears", func() { writeFixture(t, root, "sessions/a/parent/2.bash.log", "shared") }, "child"},
		{"artifact changes", func() { writeFixture(t, root, "sessions/a/parent/2.bash.log", "shared and longer") }, "child"},
		{"child artifact overrides shared artifact", func() { writeFixture(t, root, "sessions/a/parent/child/2.bash.log", "own") }, "child"},
		{"child artifact disappears", func() { remove("sessions/a/parent/child/2.bash.log") }, "child"},
		{"artifact disappears", func() { remove("sessions/a/parent/2.bash.log") }, "child"},
		{"agent output appears", func() { writeFixture(t, root, "sessions/a/parent/Peer.md", "output") }, "child"},
		{"second agent output appears", func() { writeFixture(t, root, "sessions/a/parent/Peer.json", "{}") }, "child"},
		{"agent output changes", func() { writeFixture(t, root, "sessions/a/parent/Peer.md", "longer output") }, "child"},
		{"agent output disappears", func() { remove("sessions/a/parent/Peer.md") }, "child"},
		{"file mentioned only in prose appears", func() { writeFixture(t, root, "sessions/a/parent/local/9.log", "notes") }, ""},
		{"spilled output appears", func() { writeFixture(t, root, "sessions/a/parent/local/4.log", "full") }, "child"},
		{"spilled output changes", func() { writeFixture(t, root, "sessions/a/parent/local/4.log", "full and longer") }, "child"},
		{"same number appears outside the shared directory", func() { writeFixture(t, root, "sessions/a/parent/child/local/4.log", "own") }, ""},
		{"spilled output disappears", func() { remove("sessions/a/parent/local/4.log") }, "child"},
	} {
		cache.retained = 0
		step.change()
		after := sessions(t, adapter)
		read := 0
		for index := range after {
			changed := after[index].NativeID == step.changed
			if changed {
				read++
			}
			if (after[index].DiscoveryRevision != before[index].DiscoveryRevision) != changed {
				t.Fatalf("%s: revision of %s changed = %t, want %t", step.name, after[index].NativeID, !changed, changed)
			}
		}
		if cache.retained != read {
			t.Fatalf("%s: cache writes = %d, want %d", step.name, cache.retained, read)
		}
		if fresh := sessions(t, fixtureAdapter(t, root)); !reflect.DeepEqual(after, fresh) {
			t.Fatalf("%s: cached listing = %+v, want %+v", step.name, after, fresh)
		}
		before = after
	}

	writeFixture(t, root, "sessions/a/parent/2.bash.log", "one")
	writeFixture(t, root, "sessions/a/parent/2.read.log", "two")
	if _, err := adapter.Sessions(context.Background(), sessionio.SessionRequest{}); err == nil || !strings.Contains(err.Error(), "ambiguous OMP artifact reference artifact://2") {
		t.Fatalf("cached listing: got %v, want ambiguity error for artifact://2", err)
	}
}

func TestJSONEscapesInAgentReferences(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "sessions/a/file.jsonl", `{"type":"session","version":3,"id":"escaped"}`+"\n"+
		`{"type":"custom","id":"slashes","parentId":null,"customType":"x","data":"agent:\/\/Slashes"}`+"\n"+
		`{"type":"custom","id":"letter","parentId":"slashes","customType":"x","data":"\u0061gent://Letter"}`+"\n")
	writeFixture(t, root, "sessions/a/file/Slashes.md", "output")
	writeFixture(t, root, "sessions/a/file/Letter.md", "output")
	adapter := fixtureAdapter(t, root)
	outputs := map[string]bool{}
	for _, item := range items(t, adapter, sessions(t, adapter)[0]) {
		if item.Observation.NativeKind == "agent_output" {
			outputs[item.Observation.NativeKey] = true
		}
	}
	if want := map[string]bool{"agent://Slashes": true, "agent://Letter": true}; !reflect.DeepEqual(outputs, want) {
		t.Fatalf("agent outputs = %v, want %v", outputs, want)
	}
}

func TestListingReportsReadErrorsInPathOrder(t *testing.T) {
	root := t.TempDir()
	header := `{"type":"session","version":3,"id":"damaged"}` + "\n"
	entry := `{"type":"custom","id":"entry","parentId":null,"customType":"x"}` + "\n"
	writeFixture(t, root, "sessions/a/first.jsonl", header+strings.Repeat(entry, 5000)+"{}\n")
	writeFixture(t, root, "sessions/a/second.jsonl", "{}\n")
	_, err := fixtureAdapter(t, root).Sessions(context.Background(), sessionio.SessionRequest{})
	var located *sessionio.ReaderError
	if !errors.As(err, &located) || located.Locator.File.Path != "sessions/a/first.jsonl" {
		t.Fatalf("got %v, want a read error for sessions/a/first.jsonl", err)
	}
}
