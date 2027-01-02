package readercache

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	sessionio "github.com/nikitatsym/agent-session-io"
)

const testSource = "source:sha256:0123456789abcdef"

func newTestStore(t *testing.T, directory string) *Store {
	t.Helper()
	return openBuild(directory, "")
}

func openBuild(directory string, build string) *Store {
	return Open(Settings{
		Dir:     directory,
		Build:   func() (string, error) { return build, nil },
		Enabled: true,
	})
}

func TestAnUnknownBuildUsesNoCacheAndSaysWhy(t *testing.T) {
	store := Open(Settings{
		Dir:     t.TempDir(),
		Build:   func() (string, error) { return "", errors.New("no executable") },
		Enabled: true,
	})
	if _, found := store.ListingCache(testSource); found {
		t.Fatal("a store without a known build handed out a cache")
	}
	diagnostics := store.Diagnostics()
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0].String(), "no executable") {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
}

func listingCache(t *testing.T, store *Store) sessionio.ListingCache {
	t.Helper()
	cache, found := store.ListingCache(testSource)
	if !found {
		t.Fatal("an enabled store handed out no listing cache")
	}
	return cache
}

func testRef(id string, title string) sessionio.SessionRef {
	started := time.Date(2026, 7, 28, 9, 0, 0, 0, time.UTC)
	return sessionio.SessionRef{
		ID:                sessionio.SessionID(id),
		NativeID:          "native-" + id,
		Title:             title,
		DiscoveryRevision: sessionio.DiscoveryRevision("discovery-" + id),
		Native: sessionio.NativeSessionMetadata{
			Identities: []sessionio.NativeIdentity{{
				Kind:  sessionio.NativeIdentityKindSession,
				Value: "native-" + id,
			}},
		},
		Occurrence: sessionio.SourceOccurrence{
			ID:       sessionio.OccurrenceID("occurrence-" + id),
			SourceID: sessionio.SourceID(testSource),
			Harness:  sessionio.HarnessClaude,
		},
		CreatedAt: &started,
		Diagnostics: []sessionio.Diagnostic{{
			Code:     "claude_invalid_timestamp",
			Severity: sessionio.DiagnosticSeverityWarning,
			Message:  "invalid Claude timestamp",
		}},
	}
}

func cacheFile(t *testing.T, directory string) string {
	t.Helper()
	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatalf("read cache directory: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("cache directory holds %d files, want 1", len(entries))
	}
	return filepath.Join(directory, entries[0].Name())
}

func TestARetainedRecordSurvivesAFlushByteForByte(t *testing.T) {
	directory := t.TempDir()
	store := newTestStore(t, directory)
	retained := testRef("session-a", "first record")
	references := []string{"agent://Peer", "artifact://2"}
	listingCache(t, store).Retain("occurrence-a", "stamp-1", retained, references)
	store.Flush()

	reopened := newTestStore(t, directory)
	loaded, loadedReferences, found := listingCache(t, reopened).Lookup("occurrence-a", "stamp-1")
	if !found {
		t.Fatal("a retained record was not reused")
	}
	if !slices.Equal(loadedReferences, references) {
		t.Fatalf("references = %q, want %q", loadedReferences, references)
	}
	before, err := json.Marshal(retained)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(loaded)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("reused record differs\nbefore: %s\nafter:  %s", before, after)
	}
	if diagnostics := reopened.Diagnostics(); len(diagnostics) != 0 {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
}

func TestAChangedStampIsAMiss(t *testing.T) {
	directory := t.TempDir()
	store := newTestStore(t, directory)
	cache := listingCache(t, store)
	cache.Retain("occurrence-a", "stamp-1", testRef("session-a", "first"), nil)
	if _, _, found := cache.Lookup("occurrence-a", "stamp-2"); found {
		t.Fatal("a changed stamp was reused")
	}
}

// retainTwo writes and flushes two listing records into one cache file.
func retainTwo(t *testing.T, directory string) {
	t.Helper()
	store := newTestStore(t, directory)
	cache := listingCache(t, store)
	cache.Retain("occurrence-a", "stamp-1", testRef("session-a", "first"), nil)
	cache.Retain("occurrence-b", "stamp-2", testRef("session-b", "second"), nil)
	store.Flush()
}

// requireDiscarded proves that no record of an unusable file was reused and
// that the discard was reported.
func requireDiscarded(t *testing.T, directory string) {
	t.Helper()
	store := newTestStore(t, directory)
	if _, _, found := listingCache(t, store).Lookup("occurrence-a", "stamp-1"); found {
		t.Fatal("a record of an unusable cache file was reused")
	}
	diagnostics := store.Diagnostics()
	if len(diagnostics) != 1 ||
		!strings.Contains(diagnostics[0].String(), "reader cache: discarded") {
		t.Fatalf("diagnostics = %v", diagnostics)
	}
}

// A cache file whose records do not carry the current schema is discarded
// whole: one unusable record never yields a partly reused listing.
func TestAnUnknownSchemaDiscardsTheWholeFile(t *testing.T) {
	directory := t.TempDir()
	retainTwo(t, directory)
	path := cacheFile(t, directory)
	mustWrite(t, path, strings.ReplaceAll(
		string(mustRead(t, path)),
		Schema,
		"sessionio.readercache/v0",
	))
	requireDiscarded(t, directory)
}

func TestAFileFromAnotherBuildIsReplacedWithoutAWarning(t *testing.T) {
	directory := t.TempDir()
	retainTwo(t, directory) // No build ID.
	for _, build := range []string{"1.0 aaaa", "1.0 bbbb"} {
		for _, known := range []bool{false, true} {
			store := openBuild(directory, build)
			cache := listingCache(t, store)
			if _, _, found := cache.Lookup("occurrence-a", "stamp-1"); found != known {
				t.Fatalf("build %q reused the record: %v, want %v", build, found, known)
			}
			cache.Retain("occurrence-a", "stamp-1", testRef("session-a", build), nil)
			store.Flush()
			if diagnostics := store.Diagnostics(); len(diagnostics) != 0 {
				t.Fatalf("diagnostics = %v", diagnostics)
			}
		}
	}
}

func TestATornRecordDiscardsTheWholeFile(t *testing.T) {
	directory := t.TempDir()
	retainTwo(t, directory)
	path := cacheFile(t, directory)
	lines := strings.Split(strings.TrimRight(string(mustRead(t, path)), "\n"), "\n")
	last := lines[len(lines)-1]
	lines[len(lines)-1] = last[:len(last)/2]
	mustWrite(t, path, strings.Join(lines, "\n")+"\n")
	requireDiscarded(t, directory)
}

// A rewritten file holds exactly what this run listed, so an occurrence that
// disappeared leaves no entry behind.
func TestAFlushDropsAnOccurrenceThisRunDidNotList(t *testing.T) {
	directory := t.TempDir()
	retainTwo(t, directory)

	second := newTestStore(t, directory)
	if _, _, found := listingCache(t, second).Lookup("occurrence-a", "stamp-1"); !found {
		t.Fatal("the first record was not reused")
	}
	second.Flush()

	third := newTestStore(t, directory)
	if _, _, found := listingCache(t, third).Lookup("occurrence-b", "stamp-2"); found {
		t.Fatal("an unlisted occurrence survived the rewrite")
	}
}

func TestAnUntouchedSourceIsNotRewritten(t *testing.T) {
	directory := t.TempDir()
	store := newTestStore(t, directory)
	listingCache(t, store).Retain("occurrence-a", "stamp-1", testRef("session-a", "x"), nil)
	store.Flush()
	path := cacheFile(t, directory)
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	idle := newTestStore(t, directory)
	if _, found := idle.ListingCache(testSource); !found {
		t.Fatal("an enabled store handed out no listing cache")
	}
	idle.Flush()
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("a source nobody listed was rewritten")
	}
}

func TestADisabledStoreHandsOutNoCache(t *testing.T) {
	store := Open(Settings{Dir: t.TempDir(), Enabled: false})
	if _, found := store.ListingCache(testSource); found {
		t.Fatal("a disabled store handed out a cache")
	}
	if store.Enabled() {
		t.Fatal("a disabled store reports itself enabled")
	}
	store.Flush()
}

func TestAStoreWithoutADirectoryIsDisabled(t *testing.T) {
	store := Open(Settings{Enabled: true})
	if store.Enabled() {
		t.Fatal("a store without a directory reports itself enabled")
	}
}

// The cache file name must be usable on every platform: a source ID carries
// separators Windows rejects.
func TestTheCacheFileNameIsPortable(t *testing.T) {
	name := fileName("source:sha256:abc/def")
	if strings.ContainsAny(name, `:/\<>"|?*`) {
		t.Fatalf("cache file name = %q", name)
	}
	if name != "source-sha256-abc-def.ndjson" {
		t.Fatalf("cache file name = %q", name)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func mustWrite(t *testing.T, path string, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
