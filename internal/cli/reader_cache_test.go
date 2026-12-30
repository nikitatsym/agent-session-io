package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nikitatsym/agent-session-io/internal/buildinfo"
)

// listingFixture drives the real command tree over the repository reader
// fixtures with an advisory cache directory of its own.
type listingFixture struct {
	t          *testing.T
	configPath string
	cacheDir   string
}

// newListingFixture lists the repository reader fixtures, which carry the
// diagnostics and odd records a retained entry must reproduce.
func newListingFixture(t *testing.T) *listingFixture {
	t.Helper()
	testdata, err := filepath.Abs(filepath.Join("..", "..", "testdata"))
	if err != nil {
		t.Fatal(err)
	}
	return newListingFixtureOver(
		t,
		filepath.Join(testdata, "codex"),
		filepath.Join(testdata, "claude"),
	)
}

// newReadableListingFixture isolates timestamp and cache behavior.
func newReadableListingFixture(t *testing.T) *listingFixture {
	t.Helper()
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	writeReadableRollout(t, codexHome, "c0000000-0000-4000-8000-000000000001")
	claudeDir := filepath.Join(root, "claude")
	if err := os.MkdirAll(filepath.Join(claudeDir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	return newListingFixtureOver(t, codexHome, claudeDir)
}

func writeReadableRollout(t *testing.T, codexHome string, id string) string {
	t.Helper()
	rollout := filepath.Join(
		codexHome, "sessions", "2026", "07", "28",
		"rollout-2026-07-28T09-00-00-"+id+".jsonl",
	)
	if err := os.MkdirAll(filepath.Dir(rollout), 0o755); err != nil {
		t.Fatal(err)
	}
	records := strings.Join([]string{
		`{"timestamp":"2026-07-28T09:00:00Z","type":"session_meta","payload":` +
			`{"id":"` + id + `",` +
			`"timestamp":"2026-07-28T08:59:00Z","cwd":"/workspace","model_provider":"openai"}}`,
		`{"timestamp":"2026-07-28T09:00:05Z","type":"response_item","payload":` +
			`{"type":"message","role":"user","content":` +
			`[{"type":"input_text","text":"activity resolution"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(rollout, []byte(records), 0o644); err != nil {
		t.Fatal(err)
	}
	return rollout
}

func newListingFixtureOver(
	t *testing.T,
	codexHome string,
	claudeDir string,
) *listingFixture {
	t.Helper()
	root := t.TempDir()
	fixture := &listingFixture{
		t:          t,
		configPath: filepath.Join(root, "config.toml"),
		cacheDir:   filepath.Join(root, "cache"),
	}
	// Literal strings: a TOML basic string would eat a Windows separator.
	config := fmt.Sprintf(
		"schema = \"sessionio.config/v1\"\n\n"+
			"[sources.codex]\nhome = '%s'\n\n"+
			"[sources.claude]\nconfig_dir = '%s'\n\n"+
			"[sources.omp]\nagent_dir = 'empty-omp'\n\n"+
			"[cache]\ndir = '%s'\n",
		codexHome,
		claudeDir,
		fixture.cacheDir,
	)
	if err := os.WriteFile(fixture.configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture
}

// runRootCommand executes the real command tree against one configuration
// file, exactly as one invocation of the binary does.
func runRootCommand(
	configPath string,
	arguments ...string,
) (string, string, error) {
	return runRootCommandContext(context.Background(), configPath, arguments...)
}

func runRootCommandContext(
	ctx context.Context,
	configPath string,
	arguments ...string,
) (string, string, error) {
	root := newRoot(buildinfo.Info{Version: "0.0.0-test"}, rootOptions{
		newRegistry:          newDefaultRegistry,
		newPresenceProviders: newDefaultPresenceProviders,
	})
	var output bytes.Buffer
	var diagnostic bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&diagnostic)
	root.SetArgs(append([]string{"--config", configPath}, arguments...))
	err := root.ExecuteContext(ctx)
	return output.String(), diagnostic.String(), err
}

func (fixture *listingFixture) run(arguments ...string) (string, string) {
	fixture.t.Helper()
	output, diagnostic, err := runRootCommand(fixture.configPath, arguments...)
	if err != nil {
		fixture.t.Fatalf("%v: %v\n%s", arguments, err, diagnostic)
	}
	return output, diagnostic
}

func (fixture *listingFixture) cacheFiles() []string {
	fixture.t.Helper()
	entries, err := os.ReadDir(fixture.cacheDir)
	if err != nil {
		fixture.t.Fatalf("read cache directory: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, filepath.Join(fixture.cacheDir, entry.Name()))
	}
	return names
}

// listingArguments covers the human and machine listing contracts.
func listingArguments() [][]string {
	return [][]string{
		{"list", "--format", "ndjson"},
		{"list", "--format", "json"},
		{"list"},
		{"list", "--harness", "claude", "--format", "ndjson"},
	}
}

func TestAWarmListingIsByteIdenticalInEveryFormat(t *testing.T) {
	fixture := newListingFixture(t)
	for _, arguments := range listingArguments() {
		coldOut, coldErr := fixture.run(arguments...)
		warmOut, warmErr := fixture.run(arguments...)
		if coldOut != warmOut {
			t.Fatalf("%v stdout differs\ncold: %s\nwarm: %s",
				arguments, coldOut, warmOut)
		}
		if coldErr != warmErr {
			t.Fatalf("%v stderr differs\ncold: %s\nwarm: %s",
				arguments, coldErr, warmErr)
		}
		if coldOut == "" {
			t.Fatalf("%v listed nothing", arguments)
		}
	}
	if len(fixture.cacheFiles()) != 2 {
		t.Fatalf("cache files = %v, want one per source", fixture.cacheFiles())
	}
}

func TestListingDatesAreIdenticalWithBoundsAndWarmCache(t *testing.T) {
	fixture := newReadableListingFixture(t)
	unfiltered, _ := fixture.run("list", "--format", "ndjson")
	if !strings.Contains(unfiltered, `"created_at":"2026-07-28T08:59:00Z"`) ||
		!strings.Contains(unfiltered, `"last_message_at":"2026-07-28T09:00:05Z"`) {
		t.Fatalf("listing dates = %s", unfiltered)
	}
	for _, field := range []string{"created_at", "last_message_at"} {
		arguments := []string{"list", "--time-field", field, "--since", "2000-01-01T00:00:00Z", "--format", "ndjson"}
		bounded, _ := fixture.run(arguments...)
		warm, _ := fixture.run(arguments...)
		if bounded != unfiltered || warm != unfiltered {
			t.Fatalf("%s bounded/warm listing changed dates\nunfiltered: %s\nbounded: %s\nwarm: %s", field, unfiltered, bounded, warm)
		}
	}
}

// The cache is advisory: an unusable file is reported and replaced, and the
// listing it could not serve is identical to the one that read the sources.
func TestACorruptCacheFileIsReportedAndReplaced(t *testing.T) {
	fixture := newListingFixture(t)
	cold, _ := fixture.run("list", "--format", "ndjson")
	for _, path := range fixture.cacheFiles() {
		if err := os.WriteFile(path, []byte("not a cache file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	discarded, diagnostic := fixture.run("list", "--format", "ndjson")
	if discarded != cold {
		t.Fatalf("a corrupt cache changed the listing\ncold: %s\nafter: %s",
			cold, discarded)
	}
	if !strings.Contains(diagnostic, "reader cache: discarded") {
		t.Fatalf("stderr = %q", diagnostic)
	}
	repaired, diagnostic := fixture.run("list", "--format", "ndjson")
	if repaired != cold || strings.Contains(diagnostic, "discarded") {
		t.Fatalf("the discarded file was not replaced: %q", diagnostic)
	}
}

// Selector resolution and completion list through the same cached path, so
// they answer identically warm and cold.
func TestSelectorsAndCompletionUseTheCachedListing(t *testing.T) {
	fixture := newListingFixture(t)
	listed, _ := fixture.run("list", "--format", "ndjson")
	selector := firstSessionDigest(t, listed)
	coldShow, _ := fixture.run("show", selector)
	warmShow, _ := fixture.run("show", selector)
	if coldShow != warmShow || coldShow == "" {
		t.Fatalf("show differs warm\ncold: %s\nwarm: %s", coldShow, warmShow)
	}
	coldCompletions, _ := fixture.run("__complete", "show", "")
	warmCompletions, _ := fixture.run("__complete", "show", "")
	if coldCompletions != warmCompletions || coldCompletions == "" {
		t.Fatalf("completion differs warm\ncold: %s\nwarm: %s",
			coldCompletions, warmCompletions)
	}
}

func TestCompletionReportsBrokenRolloutAndPreservesCache(t *testing.T) {
	root := t.TempDir()
	codexHome := filepath.Join(root, "codex")
	writeReadableRollout(t, codexHome, "c0000000-0000-4000-8000-000000000001")
	broken := writeReadableRollout(t, codexHome, "c0000000-0000-4000-8000-000000000002")
	fixture := newListingFixtureOver(t, codexHome, filepath.Join(root, "claude"))
	fixture.run("list")
	retained := fixture.cacheContents()
	if err := os.WriteFile(broken, []byte("not a rollout\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, command := range []string{"show", "export"} {
		output, _, err := runRootCommand(fixture.configPath, "__complete", command, "")
		if ExitCode(err) != exitRuntime || !strings.Contains(err.Error(), filepath.Base(broken)) {
			t.Errorf("%s completion error = %v, want the broken rollout", command, err)
		}
		if output != ":4\n" {
			t.Errorf("%s completion stdout = %q, want no suggestions and no files", command, output)
		}
		if after := fixture.cacheContents(); after != retained {
			t.Errorf("%s completion changed the cache\nbefore: %s\nafter: %s", command, retained, after)
		}
	}
}

func TestCompletionRejectsInvalidConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(configPath, []byte("schema = \"unknown\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	output, _, err := runRootCommand(configPath, "__complete", "show", "")
	if ExitCode(err) != exitInvalid || output != ":4\n" {
		t.Fatalf("stdout = %q, error = %v", output, err)
	}
}

func (fixture *listingFixture) cacheContents() string {
	fixture.t.Helper()
	var contents strings.Builder
	for _, path := range fixture.cacheFiles() {
		data, err := os.ReadFile(path)
		if err != nil {
			fixture.t.Fatal(err)
		}
		fmt.Fprintf(&contents, "%s\n%s", filepath.Base(path), data)
	}
	return contents.String()
}

func firstSessionDigest(t *testing.T, listing string) string {
	t.Helper()
	const marker = `"id":"session:sha256:`
	index := strings.Index(listing, marker)
	if index < 0 {
		t.Fatalf("listing carries no session ID: %s", listing)
	}
	digest := listing[index+len(marker):]
	end := strings.IndexByte(digest, '"')
	if end < 0 {
		t.Fatalf("listing carries no session ID: %s", listing)
	}
	return digest[:end]
}
