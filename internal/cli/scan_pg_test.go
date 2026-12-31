//go:build pgintegration

package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/catalog"
	"github.com/nikitatsym/agent-session-io/internal/config"
	"github.com/nikitatsym/agent-session-io/internal/readercache"
)

const cliEndpointEnv = "SESSIONIO_TEST_DATABASE_URL"

var cliSchemaSequence atomic.Int64

// scanFixture owns one temporary Codex corpus and one temporary catalog schema.
type scanFixture struct {
	t          *testing.T
	home       string
	claude     string
	configPath string
	schema     string
	dsn        string
}

func newScanFixture(t *testing.T) *scanFixture {
	t.Helper()
	dsn := os.Getenv(cliEndpointEnv)
	if dsn == "" {
		t.Fatalf("%s must be set for pgintegration tests", cliEndpointEnv)
	}
	root := t.TempDir()
	fixture := &scanFixture{
		t:    t,
		home: filepath.Join(root, "codex"),
		schema: fmt.Sprintf(
			"sessionio_cli_%d_%d",
			os.Getpid(),
			cliSchemaSequence.Add(1),
		),
		dsn: dsn,
	}
	fixture.configPath = filepath.Join(root, "config.toml")
	if err := os.MkdirAll(fixture.home, 0o755); err != nil {
		t.Fatal(err)
	}
	// Both roots are declared: an undeclared Claude root would fall back to the
	// developer's real corpus.
	fixture.claude = filepath.Join(root, "claude")
	if err := os.MkdirAll(fixture.claude, 0o755); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(
		"schema = \"sessionio.config/v1\"\n\n"+
			"[sources.codex]\nhome = %q\n\n"+
			"[sources.claude]\nconfig_dir = %q\n\n"+
			"[sources.omp]\nagent_dir = 'empty-omp'\n\n"+
			// A test never touches the user cache directory.
			"[cache]\ndir = %q\n\n"+
			"[search]\nbackend = \"postgres\"\ndsn = %q\nschema_name = %q\n",
		fixture.home,
		fixture.claude,
		filepath.Join(root, "cache"),
		dsn,
		fixture.schema,
	)
	if err := os.WriteFile(fixture.configPath, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fixture.dropSchema)
	return fixture
}

func (fixture *scanFixture) dropSchema() {
	ctx := context.Background()
	connection, err := pgx.Connect(ctx, fixture.dsn)
	if err != nil {
		fixture.t.Fatalf("connect to drop schema: %v", err)
	}
	defer func() {
		if err := connection.Close(ctx); err != nil {
			fixture.t.Errorf("close drop connection: %v", err)
		}
	}()
	if _, err := connection.Exec(
		ctx,
		"DROP SCHEMA IF EXISTS "+pgx.Identifier{fixture.schema}.Sanitize()+" CASCADE",
	); err != nil {
		fixture.t.Fatalf("drop schema %s: %v", fixture.schema, err)
	}
}

func (fixture *scanFixture) rollout(name string, records ...string) string {
	fixture.t.Helper()
	path := filepath.Join(
		fixture.home,
		"sessions", "2026", "07", "27",
		"rollout-2026-07-27T10-00-00-"+name+".jsonl",
	)
	fixture.write(path, records...)
	return path
}

// claudeTranscript writes one Claude transcript into the fixture project.
func (fixture *scanFixture) claudeTranscript(id string, records ...string) string {
	fixture.t.Helper()
	path := filepath.Join(fixture.claude, "projects", "-workspace", id+".jsonl")
	fixture.write(path, records...)
	return path
}

func claudeRecord(session string, uuid string, text string) string {
	return fmt.Sprintf(
		`{"type":"user","uuid":%q,"sessionId":%q,`+
			`"timestamp":"2026-07-27T10:00:00Z","message":`+
			`{"role":"user","content":%q}}`,
		uuid,
		session,
		text,
	)
}

func claudeForkRecord(session string, parent string, target string) string {
	return fmt.Sprintf(
		`{"type":"user","uuid":"fork-record","sessionId":%q,`+
			`"timestamp":"2026-07-27T10:01:00Z","forkedFrom":`+
			`{"sessionId":%q,"messageUuid":%q},"message":`+
			`{"role":"user","content":"forked from a peer record"}}`,
		session,
		parent,
		target,
	)
}

func (fixture *scanFixture) write(path string, records ...string) {
	fixture.t.Helper()
	fixture.writeBytes(path, []byte(strings.Join(records, "\n")+"\n"))
}

func (fixture *scanFixture) writeBytes(path string, body []byte) {
	fixture.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		fixture.t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		fixture.t.Fatal(err)
	}
	fixture.touch(path)
}

// touch advances the modification time so a same-size rewrite still changes the
// adapter's discovery token.
func (fixture *scanFixture) touch(path string) {
	fixture.t.Helper()
	moment := time.Now().Add(time.Duration(cliSchemaSequence.Add(1)) * time.Second)
	if err := os.Chtimes(path, moment, moment); err != nil {
		fixture.t.Fatal(err)
	}
}

func sessionMeta(id string) string {
	return `{"timestamp":"2026-07-27T10:00:00Z","type":"session_meta","payload":` +
		`{"id":"` + id + `","cwd":"/workspace/search04",` +
		`"model_provider":"openai"}}`
}

func userRecord(second int, text string) string {
	return fmt.Sprintf(
		`{"timestamp":"2026-07-27T10:00:%02dZ","type":"response_item",`+
			`"payload":{"type":"message","role":"user",`+
			`"content":[{"type":"input_text","text":%q}]}}`,
		second,
		text,
	)
}

// nulToolOutput carries the JSON escape for U+0000 literally, so the scanned
// projection loses bytes and must report a nul_removed limitation.
func nulToolOutput(second int, call string) []string {
	return []string{
		fmt.Sprintf(
			`{"timestamp":"2026-07-27T10:00:%02dZ","type":"response_item",`+
				`"payload":{"type":"function_call","name":"shell",`+
				`"arguments":"{\"command\":\"tail build.log\"}","call_id":%q}}`,
			second,
			call,
		),
		fmt.Sprintf(
			`{"timestamp":"2026-07-27T10:00:%02dZ","type":"response_item",`+
				`"payload":{"type":"function_call_output","call_id":%q,`+
				`"output":"reading build.log\u0000: checksum mismatch\u0000"}}`,
			second+1,
			call,
		),
	}
}

func (fixture *scanFixture) run(arguments ...string) (string, string, error) {
	fixture.t.Helper()
	return runRootCommand(fixture.configPath, arguments...)
}

func (fixture *scanFixture) mustRun(arguments ...string) string {
	fixture.t.Helper()
	output, diagnostic, err := fixture.run(arguments...)
	if err != nil {
		fixture.t.Fatalf("%v: %v\n%s\n%s", arguments, err, output, diagnostic)
	}
	return output
}

// dropCache removes the advisory listing cache, so the next command lists from
// the sources themselves.
func (fixture *scanFixture) dropCache() {
	fixture.t.Helper()
	if err := os.RemoveAll(
		filepath.Join(filepath.Dir(fixture.configPath), "cache"),
	); err != nil {
		fixture.t.Fatal(err)
	}
}

func (fixture *scanFixture) initialize() {
	fixture.t.Helper()
	fixture.mustRun("catalog", "init", "--format", "json")
}

func (fixture *scanFixture) scan(arguments ...string) scanRecord {
	fixture.t.Helper()
	output := fixture.mustRun(append([]string{"scan", "--format", "json"}, arguments...)...)
	return decodeScanRecord(fixture.t, output)
}

// changingAdapter changes the sources after the listing, before the first read.
type changingAdapter struct {
	sessionio.Adapter
	change func()
}

func (adapter changingAdapter) Read(ctx context.Context, session sessionio.SessionRef) (sessionio.Stream[sessionio.ReadItem], error) {
	adapter.change()
	return adapter.Adapter.Read(ctx, session)
}

func (fixture *scanFixture) scanWhile(change func()) scanRecord {
	fixture.t.Helper()
	change = sync.OnceFunc(change)
	root, output, diagnostic := testRootWithRegistry(time.Now, nil, func(sources config.Sources, cache *readercache.Store) (*sessionio.Registry, error) {
		registry, err := newDefaultRegistry(sources, cache)
		if err != nil {
			return nil, err
		}
		var adapters []sessionio.Adapter
		for _, harness := range []sessionio.Harness{sessionio.HarnessCodex, sessionio.HarnessClaude, sessionio.HarnessOMP} {
			adapter, _ := registry.Adapter(harness)
			adapters = append(adapters, changingAdapter{adapter, change})
		}
		return sessionio.NewRegistry(adapters...)
	})
	root.SetArgs([]string{"--config", fixture.configPath, "scan", "--format", "json"})
	if err := root.Execute(); err != nil {
		fixture.t.Fatalf("scan: %v\n%s", err, diagnostic)
	}
	return decodeScanRecord(fixture.t, output.String())
}

func TestScanStoresTheSessionItRead(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000021"
	omp := filepath.Join(filepath.Dir(fixture.configPath), "empty-omp", "sessions", "a", "session.jsonl")
	write := func(changed ...string) {
		tail := func(records ...string) []string {
			if len(changed) == 0 {
				return nil
			}
			return records
		}
		fixture.rollout(id, append([]string{sessionMeta(id), userRecord(1, "before")}, tail(userRecord(2, "after"))...)...)
		fixture.claudeTranscript(id, append([]string{claudeRecord(id, "one", "before")}, tail(fmt.Sprintf(`{"type":"custom-title","sessionId":%q,"customTitle":"after"}`, id))...)...)
		fixture.write(omp, append([]string{`{"type":"session","version":3,"id":"omp","title":"before"}`}, tail(`{"type":"title_change","id":"t","parentId":null,"title":"after"}`)...)...)
	}
	write()
	fixture.initialize()
	first := fixture.scanWhile(func() { write("changed") })
	if titled := fixture.queryInt("SELECT count(*) FROM {schema}.session_revision JOIN {schema}.scan_checkpoint USING (revision_hash) WHERE title = 'after' AND snapshot_size = source_size"); titled != 2 {
		t.Errorf("sessions with the changed title and its snapshot = %d, want those of Claude and OMP", titled)
	}
	if last := fixture.queryInt("SELECT extract(second FROM last_message_at)::bigint FROM {schema}.derived_session WHERE harness = 'codex'"); last != 2 {
		t.Errorf("last Codex message at second %d, want 2", last)
	}
	second := fixture.scan()
	if first.Retention.SessionsRead != 3 || second.Retention.SessionsRead != 0 || second.Retention.SessionsReused != 3 {
		t.Errorf("scans = %+v and %+v, want the second to reuse all three sessions", first.Retention, second.Retention)
	}
}

func decodeScanRecord(t *testing.T, output string) scanRecord {
	t.Helper()
	var record scanRecord
	if err := json.Unmarshal([]byte(output), &record); err != nil {
		t.Fatalf("decode scan record: %v\n%s", err, output)
	}
	return record
}

// withConnection runs one statement against the fixture schema on its own
// connection, so a fixture never borrows the catalog's pool.
func (fixture *scanFixture) withConnection(
	statement string,
	run func(context.Context, *pgx.Conn, string),
) {
	fixture.t.Helper()
	ctx := context.Background()
	connection, err := pgx.Connect(ctx, fixture.dsn)
	if err != nil {
		fixture.t.Fatalf("connect: %v", err)
	}
	defer func() {
		if err := connection.Close(ctx); err != nil {
			fixture.t.Errorf("close: %v", err)
		}
	}()
	run(ctx, connection, strings.ReplaceAll(
		statement,
		"{schema}",
		pgx.Identifier{fixture.schema}.Sanitize(),
	))
}

func (fixture *scanFixture) queryInt(query string, arguments ...any) int64 {
	fixture.t.Helper()
	var value int64
	fixture.withConnection(query, func(
		ctx context.Context,
		connection *pgx.Conn,
		statement string,
	) {
		if err := connection.QueryRow(
			ctx,
			statement,
			arguments...,
		).Scan(&value); err != nil {
			fixture.t.Fatalf("query %q: %v", statement, err)
		}
	})
	return value
}

// exec runs one statement that returns nothing.
func (fixture *scanFixture) exec(statement string) {
	fixture.t.Helper()
	fixture.withConnection(statement, func(
		ctx context.Context,
		connection *pgx.Conn,
		prepared string,
	) {
		if _, err := connection.Exec(ctx, prepared); err != nil {
			fixture.t.Fatalf("exec %q: %v", prepared, err)
		}
	})
}

func requireChange(t *testing.T, record scanRecord, kind string, want int64) {
	t.Helper()
	if record.Checkpoints[kind] != want {
		t.Fatalf(
			"checkpoint %s = %d, want %d (%+v)",
			kind,
			record.Checkpoints[kind],
			want,
			record.Checkpoints,
		)
	}
}

func TestFirstScanRetainsEvidenceAndCheckpoints(t *testing.T) {
	fixture := newScanFixture(t)
	fixture.rollout(
		"a0000000-0000-4000-8000-000000000001",
		sessionMeta("a0000000-0000-4000-8000-000000000001"),
		userRecord(1, "the retained evidence probe"),
	)
	fixture.initialize()
	record := fixture.scan()
	if record.Counts.Sessions != 1 || record.Retention.SessionsRead != 1 ||
		record.Retention.SessionsReused != 0 {
		t.Fatalf("scan record = %+v", record)
	}
	requireChange(t, record, catalog.ChangeInitial, 1)
	if record.Retention.SnapshotsStored != 1 || record.Retention.RevisionsStored != 1 {
		t.Fatalf("retention = %+v", record.Retention)
	}
	retained := fixture.queryInt("SELECT count(*) FROM {schema}.source")
	if retained != int64(len(record.Sources)) || retained == 0 {
		t.Fatalf("retained sources = %d, reported %d", retained, len(record.Sources))
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.scan_checkpoint WHERE change_kind = $1",
		catalog.ChangeInitial,
	); got != 1 {
		t.Fatalf("initial checkpoints = %d, want 1", got)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.generation_member",
	); got != 1 {
		t.Fatalf("generation members = %d, want 1", got)
	}
	if got := fixture.queryInt(
		"SELECT uncompressed_size FROM {schema}.snapshot_blob",
	); got == 0 {
		t.Fatal("the retained snapshot is empty")
	}
}

// The reuse path is the whole point of an incremental catalog: an unchanged
// occurrence must be republished without reopening its transcript.
func TestUnchangedSessionsAreReusedWithoutRereading(t *testing.T) {
	fixture := newScanFixture(t)
	fixture.rollout(
		"a0000000-0000-4000-8000-000000000002",
		sessionMeta("a0000000-0000-4000-8000-000000000002"),
		userRecord(1, "reuse probe one"),
	)
	fixture.rollout(
		"a0000000-0000-4000-8000-000000000003",
		sessionMeta("a0000000-0000-4000-8000-000000000003"),
		userRecord(1, "reuse probe two"),
	)
	fixture.initialize()
	first := fixture.scan()
	if first.Counts.Sessions != 2 || first.Retention.SessionsRead != 2 {
		t.Fatalf("first scan = %+v", first)
	}
	firstSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "reuse probe two",
	)
	second := fixture.scan()
	if second.Retention.SessionsReused != 2 || second.Retention.SessionsRead != 0 {
		t.Fatalf("second scan = %+v", second)
	}
	requireChange(t, second, catalog.ChangeUnchanged, 2)
	if second.Counts.Sessions != first.Counts.Sessions ||
		second.Counts.Events != first.Counts.Events ||
		second.Counts.Passages != first.Counts.Passages ||
		second.Counts.Projections != first.Counts.Projections ||
		second.Counts.Evidence != first.Counts.Evidence {
		t.Fatalf("reused counts = %+v, want %+v", second.Counts, first.Counts)
	}
	secondSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "reuse probe two",
	)
	if normalizeGeneration(firstSearch) != normalizeGeneration(secondSearch) {
		t.Fatalf("reuse changed the result:\n%s\n%s", firstSearch, secondSearch)
	}
}

// normalizeGeneration removes the only field a rescan is expected to change.
func normalizeGeneration(record string) string {
	for _, generation := range []string{"1", "2", "3"} {
		record = strings.ReplaceAll(
			record,
			`"catalog_generation":`+generation+`,`,
			`"catalog_generation":N,`,
		)
	}
	return record
}

func TestCheckpointsClassifyEveryContainerChange(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000004"
	path := fixture.rollout(id, sessionMeta(id), userRecord(1, "append base"))
	fixture.initialize()
	fixture.scan()

	fixture.write(path, sessionMeta(id), userRecord(1, "append base"),
		userRecord(2, "appended record"))
	grown := fixture.scan()
	requireChange(t, grown, catalog.ChangeGrown, 1)
	if grown.Retention.SessionsRead != 1 {
		t.Fatalf("an appended transcript was not reread: %+v", grown.Retention)
	}

	fixture.write(path, sessionMeta(id), userRecord(1, "append base"))
	truncated := fixture.scan()
	requireChange(t, truncated, catalog.ChangeTruncated, 1)

	fixture.write(path, sessionMeta(id), userRecord(1, "append BASE"))
	rewritten := fixture.scan()
	requireChange(t, rewritten, catalog.ChangeRewritten, 1)

	replacement := filepath.Join(fixture.home, "replacement.jsonl")
	fixture.write(replacement, sessionMeta(id), userRecord(1, "replaced body"))
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	fixture.touch(path)
	replaced := fixture.scan()
	requireChange(t, replaced, catalog.ChangeReplaced, 1)
}

func TestDisappearedOccurrenceIsTombstoned(t *testing.T) {
	fixture := newScanFixture(t)
	first := "a0000000-0000-4000-8000-000000000005"
	second := "a0000000-0000-4000-8000-000000000006"
	fixture.rollout(first, sessionMeta(first), userRecord(1, "kept"))
	removed := fixture.rollout(second, sessionMeta(second), userRecord(1, "gone"))
	fixture.initialize()
	fixture.scan()
	if err := os.Remove(removed); err != nil {
		t.Fatal(err)
	}
	record := fixture.scan()
	if record.Tombstones.Occurrences != 1 || record.Tombstones.Sources != 0 {
		t.Fatalf("tombstones = %+v", record.Tombstones)
	}
	if record.Counts.Sessions != 1 {
		t.Fatalf("sessions after disappearance = %d, want 1", record.Counts.Sessions)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source_occurrence" +
			" WHERE disappeared_at IS NOT NULL",
	); got != 1 {
		t.Fatalf("tombstoned occurrences = %d, want 1", got)
	}
	// The retained evidence of a disappeared occurrence survives its tombstone.
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.session_revision",
	); got != 2 {
		t.Fatalf("retained revisions = %d, want 2", got)
	}
}

// Equal bytes share one compressed blob without merging two observations.
func TestCopiedSourcesShareOneBlobAndStayDistinct(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000007"
	records := []string{sessionMeta(id), userRecord(1, "copied corpus probe")}
	fixture.rollout(id, records...)
	fixture.write(
		filepath.Join(
			fixture.home, "sessions", "2026", "07", "28",
			"rollout-2026-07-28T10-00-00-"+id+".jsonl",
		),
		records...,
	)
	fixture.initialize()
	record := fixture.scan()
	if record.Counts.Sessions != 2 {
		t.Fatalf("copied sources merged: %+v", record.Counts)
	}
	if record.Retention.SnapshotsStored != 1 || record.Retention.SnapshotsReused != 1 {
		t.Fatalf("blob reuse = %+v", record.Retention)
	}
	if got := fixture.queryInt("SELECT count(*) FROM {schema}.snapshot_blob"); got != 1 {
		t.Fatalf("snapshot blobs = %d, want 1", got)
	}
	if got := fixture.queryInt(
		"SELECT count(DISTINCT revision_hash) FROM {schema}.session_revision",
	); got != 2 {
		t.Fatalf("session revisions = %d, want 2", got)
	}
	if got := fixture.queryInt(
		"SELECT count(DISTINCT occurrence_id) FROM {schema}.source_occurrence",
	); got != 2 {
		t.Fatalf("source occurrences = %d, want 2", got)
	}
}

func TestPartialScanPublishesAndReportsFailedSources(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000008"
	fixture.rollout(id, `{"type":"response_item","payload":{}}`)
	fixture.initialize()
	if _, _, err := fixture.run("scan", "--format", "json"); err == nil {
		t.Fatal("a broken source did not fail the default scan")
	}
	output, _, err := fixture.run("scan", "--format", "json", "--partial")
	if ExitCode(err) != exitPartial {
		t.Fatalf("partial scan exit = %d, want %d (%v)", ExitCode(err), exitPartial, err)
	}
	record := decodeScanRecord(t, output)
	if record.State != catalog.StatePartial || len(record.FailedSources) != 1 {
		t.Fatalf("partial record = %+v", record)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.generation WHERE state = 'partial'",
	); got != 1 {
		t.Fatalf("partial generations = %d, want 1", got)
	}
}

func TestCatalogStateRoundTripsThroughAnEmptyTarget(t *testing.T) {
	source := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000009"
	source.rollout(id, sessionMeta(id), userRecord(1, "state stream probe"))
	source.initialize()
	source.scan()
	stream := filepath.Join(t.TempDir(), "state.ndjson")
	exported := source.mustRun(
		"catalog", "state", "export", "--output", stream, "--format", "json",
	)
	var exportRecord stateRecord
	if err := json.Unmarshal([]byte(exported), &exportRecord); err != nil {
		t.Fatalf("decode export record: %v", err)
	}
	target := newScanFixture(t)
	target.initialize()
	imported := target.mustRun(
		"catalog", "state", "import", "--input", stream, "--format", "json",
	)
	var importRecord stateRecord
	if err := json.Unmarshal([]byte(imported), &importRecord); err != nil {
		t.Fatalf("decode import record: %v", err)
	}
	if importRecord.Counts != exportRecord.Counts ||
		importRecord.Checksum != exportRecord.Checksum {
		t.Fatalf("import %+v does not match export %+v", importRecord, exportRecord)
	}
	if got := target.queryInt(
		"SELECT count(*) FROM {schema}.session_revision",
	); got != exportRecord.Counts.SessionRevisions {
		t.Fatalf("imported revisions = %d, want %d",
			got, exportRecord.Counts.SessionRevisions)
	}
	// A second import must refuse the now non-empty target and change nothing.
	_, _, err := target.run(
		"catalog", "state", "import", "--input", stream, "--format", "json",
	)
	if ExitCode(err) != exitInvalid {
		t.Fatalf("second import exit = %d, want %d (%v)", ExitCode(err), exitInvalid, err)
	}
	if got := target.queryInt(
		"SELECT count(*) FROM {schema}.session_revision",
	); got != exportRecord.Counts.SessionRevisions {
		t.Fatalf("refused import changed the target: %d rows", got)
	}
	if _, _, err := source.run(
		"catalog", "state", "export", "--output", stream, "--format", "json",
	); ExitCode(err) != exitInvalid {
		t.Fatalf("export overwrote an existing stream: %v", err)
	}
}

// Reuse copies the limitation rows of an unchanged session, so the rescan must
// report the same limitation count as the scan that built them.
func TestReusedSessionsKeepTheirLimitationCount(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000012"
	fixture.rollout(id, append(
		[]string{sessionMeta(id), userRecord(1, "limitation reuse probe")},
		nulToolOutput(2, "call-nul")...,
	)...)
	fixture.initialize()
	first := fixture.scan()
	if first.Counts.Limitations == 0 {
		t.Fatalf("the NUL fixture reported no limitation: %+v", first.Counts)
	}
	second := fixture.scan()
	if second.Retention.SessionsReused != 1 || second.Retention.SessionsRead != 0 {
		t.Fatalf("second scan did not reuse the session: %+v", second.Retention)
	}
	if second.Counts.Limitations != first.Counts.Limitations {
		t.Fatalf(
			"reused limitations = %d, want the %d the first scan reported",
			second.Counts.Limitations,
			first.Counts.Limitations,
		)
	}
	rows := fixture.queryInt(presentedLimitations, second.Generation)
	if rows != second.Counts.Limitations {
		t.Fatalf(
			"the reused generation holds %d limitation rows but reports %d",
			rows,
			second.Counts.Limitations,
		)
	}
	removed := fixture.queryInt(presentedRemovedBytes, second.Generation)
	if removed != 2 {
		t.Fatalf("reused removed bytes = %d, want the 2 NUL bytes", removed)
	}
}

// presentedLimitations counts the limitation rows one generation presents.
const presentedLimitations = `SELECT count(*)
FROM {schema}.projection_limitation limitation
JOIN {schema}.search_document document ON document.doc_id = limitation.doc_id
JOIN {schema}.generation_member member
	ON member.derived_id = document.derived_id
WHERE member.generation_id = $1`

const presentedRemovedBytes = `SELECT COALESCE(sum(limitation.removed_bytes), 0)
FROM {schema}.projection_limitation limitation
JOIN {schema}.search_document document ON document.doc_id = limitation.doc_id
JOIN {schema}.generation_member member
	ON member.derived_id = document.derived_id
WHERE member.generation_id = $1`

// derivedRowTables are every shared table a scan may write into.
var derivedRowTables = []string{
	"derived_session",
	"derived_event",
	"derived_evidence",
	"derived_relation",
	"derived_passage",
	"derived_passage_event",
	"search_document",
	"projection_limitation",
	"search_facet",
}

func (fixture *scanFixture) derivedRows() map[string]int64 {
	fixture.t.Helper()
	counts := make(map[string]int64, len(derivedRowTables))
	for _, table := range derivedRowTables {
		counts[table] = fixture.queryInt(
			"SELECT count(*) FROM {schema}." + table,
		)
	}
	return counts
}

// A rescan that changes nothing must cost membership rows and nothing else.
// One copied derived row fails this test.
func TestUnchangedRescanWritesNoDerivedRow(t *testing.T) {
	fixture := newScanFixture(t)
	for index := range 3 {
		id := fmt.Sprintf("b0000000-0000-4000-8000-00000000010%d", index)
		fixture.rollout(
			id,
			sessionMeta(id),
			userRecord(1, fmt.Sprintf("shared derived storage probe %d", index)),
		)
	}
	fixture.initialize()
	first := fixture.scan()
	if first.Retention.DerivedSessions != 3 || first.Retention.DerivedRows == 0 {
		t.Fatalf("the first scan built nothing: %+v", first.Retention)
	}
	before := fixture.derivedRows()
	firstSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json",
		"shared derived storage probe 1",
	)

	second := fixture.scan()
	if second.Retention.DerivedRows != 0 ||
		second.Retention.DerivedSessions != 0 {
		t.Fatalf("the rescan rematerialized derived rows: %+v", second.Retention)
	}
	if second.Retention.SessionsReused != 3 ||
		second.Retention.SessionsRead != 0 ||
		second.Retention.DerivedReused != 3 {
		t.Fatalf("the rescan did not reuse every session: %+v", second.Retention)
	}
	after := fixture.derivedRows()
	for _, table := range derivedRowTables {
		if after[table] != before[table] {
			t.Fatalf(
				"%s grew from %d to %d rows across a no-change rescan",
				table,
				before[table],
				after[table],
			)
		}
	}
	if !second.Counts.Equal(first.Counts) {
		t.Fatalf("reused counts = %+v, want %+v", second.Counts, first.Counts)
	}
	// One membership row per session is the whole cost of the new generation.
	if members := fixture.queryInt(
		"SELECT count(*) FROM {schema}.generation_member WHERE generation_id = $1",
		second.Generation,
	); members != 3 {
		t.Fatalf("memberships = %d, want 3", members)
	}
	secondSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json",
		"shared derived storage probe 1",
	)
	if normalizeGeneration(firstSearch) != normalizeGeneration(secondSearch) {
		t.Fatalf("reuse changed the result:\n%s\n%s", firstSearch, secondSearch)
	}
}

// supersedeBuilder relabels every retained derived row as the output of a
// builder this build no longer runs, which is what a builder-version bump
// looks like to the next scan.
func (fixture *scanFixture) supersedeBuilder() {
	fixture.t.Helper()
	fixture.queryInt(
		"WITH bumped AS (UPDATE {schema}.derived_session" +
			" SET builder_key = builder_key || ';superseded' RETURNING 1)" +
			" SELECT count(*) FROM bumped",
	)
}

// A superseded builder's rows must never be presented again: the scan rebuilds
// exactly the affected sessions and the new generation points only at the rows
// the current builders produced.
func TestBuilderBumpRebuildsAndNeverPresentsSupersededRows(t *testing.T) {
	fixture := newScanFixture(t)
	id := "b0000000-0000-4000-8000-000000000201"
	fixture.rollout(id, sessionMeta(id), userRecord(1, "builder bump probe"))
	fixture.initialize()
	first := fixture.scan()
	firstSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "builder bump probe",
	)
	fixture.supersedeBuilder()

	second := fixture.scan()
	if second.Retention.SessionsRebuilt != 1 {
		t.Fatalf("the builder bump rebuilt %d sessions, want 1",
			second.Retention.SessionsRebuilt)
	}
	if second.Retention.SessionsReused != 0 ||
		second.Retention.DerivedSessions != 1 ||
		second.Retention.DerivedRows != first.Retention.DerivedRows {
		t.Fatalf("the rebuild did not rewrite the session: %+v", second.Retention)
	}
	if stale := fixture.queryInt(
		"SELECT count(*) FROM {schema}.generation_member member"+
			" JOIN {schema}.derived_session session"+
			" ON session.id = member.derived_id"+
			" WHERE member.generation_id = $1"+
			" AND session.builder_key LIKE '%superseded'",
		second.Generation,
	); stale != 0 {
		t.Fatalf("the new generation presents %d superseded rows", stale)
	}
	// A rebuild changes the membership, so the resolution diagnostic is not
	// recomputed; every row count must still match what the build reported.
	if second.Counts.Relations != first.Counts.Relations ||
		second.Counts.Events != first.Counts.Events ||
		second.Counts.Passages != first.Counts.Passages ||
		second.Counts.Projections != first.Counts.Projections {
		t.Fatalf("rebuilt counts = %+v, want %+v", second.Counts, first.Counts)
	}
	if second.Counts.ResolvedRelations != nil {
		t.Fatalf("a refresh computed the relation resolution: %+v", second.Counts)
	}
	secondSearch := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "builder bump probe",
	)
	if normalizeRebuilt(firstSearch) != normalizeRebuilt(secondSearch) {
		t.Fatalf("the rebuild changed the answer:\n%s\n%s",
			firstSearch, secondSearch)
	}
}

// passageIdentity matches the surrogate key of one rebuilt passage row.
var passageIdentity = regexp.MustCompile(`"passage":\{"id":\d+,`)

// normalizeRebuilt removes the two facts a rebuild is allowed to change: the
// generation it answered from and the surrogate keys of the rewritten rows.
func normalizeRebuilt(record string) string {
	return passageIdentity.ReplaceAllString(
		normalizeGeneration(record),
		`"passage":{"id":N,`,
	)
}

// A scan that cannot read a source publishes nothing, so the active generation
// still answers byte for byte what it answered before.
func TestAScanThatCannotReadItsSourcesLeavesTheAnswerUnchanged(t *testing.T) {
	fixture := newScanFixture(t)
	id := "b0000000-0000-4000-8000-000000000202"
	path := fixture.rollout(id, sessionMeta(id), userRecord(1, "unreadable probe"))
	fixture.initialize()
	first := fixture.scan()
	before := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "unreadable probe",
	)
	fixture.supersedeBuilder()
	unreadable(t, path)
	if _, _, err := fixture.run("scan", "--format", "json"); err == nil {
		t.Fatal("a scan of an unreadable source reported success")
	}
	after := fixture.mustRun(
		"search", "--mode", "literal", "--format", "json", "unreadable probe",
	)
	if before != after {
		t.Fatalf("the failed scan changed the answer:\n%s\n%s", before, after)
	}
	if generation := fixture.queryInt(
		"SELECT generation_id FROM {schema}.active_generation",
	); generation != first.Generation {
		t.Fatalf("active generation = %d, want %d", generation, first.Generation)
	}
}

// A moved transcript is a new occurrence of the same source: the old occurrence
// disappeared, the bytes are shared, and neither observation absorbs the other.
func TestMovedSourceTombstonesTheOldOccurrenceAndSharesTheBlob(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000013"
	from := fixture.rollout(
		id,
		sessionMeta(id),
		userRecord(1, "moved source probe"),
	)
	fixture.initialize()
	first := fixture.scan()
	if first.Counts.Sessions != 1 || first.Retention.SnapshotsStored != 1 {
		t.Fatalf("first scan = %+v", first)
	}
	to := filepath.Join(
		fixture.home,
		"sessions", "2026", "07", "28",
		"rollout-2026-07-28T10-00-00-"+id+".jsonl",
	)
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	second := fixture.scan()
	if second.Counts.Sessions != 1 || second.Retention.SessionsRead != 1 {
		t.Fatalf("the moved transcript was not rescanned: %+v", second)
	}
	if second.Tombstones.Occurrences != 1 || second.Tombstones.Sources != 0 {
		t.Fatalf("tombstones = %+v, want the old occurrence only", second.Tombstones)
	}
	if second.Retention.SnapshotsStored != 0 || second.Retention.SnapshotsReused != 1 {
		t.Fatalf("the moved bytes were stored again: %+v", second.Retention)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.snapshot_blob",
	); got != 1 {
		t.Fatalf("snapshot blobs = %d, want the one shared blob", got)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source_occurrence" +
			" WHERE disappeared_at IS NOT NULL",
	); got != 1 {
		t.Fatalf("tombstoned occurrences = %d, want 1", got)
	}
	live := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source_occurrence"+
			" WHERE disappeared_at IS NULL AND locator_path = $1",
		filepath.ToSlash(strings.TrimPrefix(to, fixture.home+string(filepath.Separator))),
	)
	if live != 1 {
		t.Fatalf("live occurrences at the new path = %d, want 1", live)
	}
	// The move must not merge the two observations into one identity.
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source_occurrence",
	); got != 2 {
		t.Fatalf("retained occurrences = %d, want 2", got)
	}
	if got := fixture.queryInt(
		"SELECT count(DISTINCT session_key) FROM {schema}.session_revision",
	); got != 2 {
		t.Fatalf("retained session keys = %d, want 2", got)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source",
	); got != int64(len(second.Sources)) {
		t.Fatalf("retained sources = %d, reported %d", got, len(second.Sources))
	}
}

// A symlinked transcript is never a second observation: the adapter skips it,
// so the catalog retains one occurrence for the one real container.
func TestSymlinkedTranscriptIsNeverRetained(t *testing.T) {
	fixture := newScanFixture(t)
	id := "a0000000-0000-4000-8000-000000000010"
	real := fixture.rollout(id, sessionMeta(id), userRecord(1, "symlink probe"))
	link := filepath.Join(
		filepath.Dir(real),
		"rollout-2026-07-27T11-00-00-a0000000-0000-4000-8000-000000000011.jsonl",
	)
	if err := os.Symlink(real, link); err != nil {
		t.Fatalf("create fixture symlink: %v", err)
	}
	fixture.initialize()
	record := fixture.scan()
	if record.Counts.Sessions != 1 || record.Retention.ObservedOccurred != 1 {
		t.Fatalf("symlink became an observation: %+v", record)
	}
	if got := fixture.queryInt(
		"SELECT count(*) FROM {schema}.source_occurrence",
	); got != 1 {
		t.Fatalf("retained occurrences = %d, want 1", got)
	}
}

// A record-level fork target resolves from the rows the generation presents,
// so no peer transcript is read and no reader-side resolution is needed.
func TestARecordLevelForkTargetResolvesFromRetainedRows(t *testing.T) {
	fixture := newScanFixture(t)
	peer := "d0000000-0000-4000-8000-000000000301"
	fork := "d0000000-0000-4000-8000-000000000302"
	twin := "d0000000-0000-4000-8000-000000000303"
	fixture.claudeTranscript(peer, claudeRecord(peer, "fork-target", "peer"))
	fixture.claudeTranscript(
		fork,
		claudeRecord(fork, "fork-opening", "opening"),
		claudeForkRecord(fork, peer, "fork-target"),
	)
	fixture.initialize()
	first := fixture.scan()
	if *first.Counts.UnresolvedRelations != 0 || *first.Counts.ResolvedRelations == 0 {
		t.Fatalf("relations = %#v", first.Counts)
	}

	// A second retained record carrying the same native key makes the target
	// ambiguous, which the scan must report instead of guessing. Resolution is
	// a full-build diagnostic, so the ambiguous corpus is built from scratch.
	ambiguous := newScanFixture(t)
	ambiguous.claudeTranscript(peer, claudeRecord(peer, "fork-target", "peer"))
	ambiguous.claudeTranscript(
		fork,
		claudeRecord(fork, "fork-opening", "opening"),
		claudeForkRecord(fork, peer, "fork-target"),
	)
	ambiguous.claudeTranscript(twin, claudeRecord(twin, "fork-target", "twin"))
	ambiguous.initialize()
	second := ambiguous.scan()
	if *second.Counts.UnresolvedRelations != 1 {
		t.Fatalf("ambiguous relations = %#v", second.Counts)
	}
	if ambiguous.queryInt(
		"SELECT count(*) FROM {schema}.derived_event WHERE native_key = 'fork-target'",
	) != 2 {
		t.Fatal("the native key was not retained on both event rows")
	}
}
