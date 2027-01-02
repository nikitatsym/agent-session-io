//go:build pgintegration

package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func ompScanFixture(t *testing.T) (*scanFixture, string) {
	t.Helper()
	fixture := newScanFixture(t)
	root := filepath.Join(filepath.Dir(fixture.configPath), "omp")
	configuration, err := os.ReadFile(fixture.configPath)
	if err != nil {
		t.Fatal(err)
	}
	configuration = append(configuration, []byte("\n[sources.omp]\nagent_dir='omp'\n")...)
	configuration = []byte(strings.Replace(string(configuration), "[sources.omp]\nagent_dir = 'empty-omp'\n\n", "", 1))
	if err := os.WriteFile(fixture.configPath, configuration, 0o600); err != nil {
		t.Fatal(err)
	}
	return fixture, root
}

func (fixture *scanFixture) parentRelations(root string, generation int64, nativeID string) []string {
	fixture.t.Helper()
	var relations []string
	fixture.withConnection(`SELECT relation.kind || ' ' || relation.to_kind || ' ' || CASE relation.to_kind
			WHEN 'session' THEN coalesce((SELECT DISTINCT locator_path FROM {schema}.derived_session WHERE session_key = relation.to_ref), 'unknown')
			ELSE replace(relation.to_ref, $3, '') END
		FROM {schema}.derived_relation relation
		JOIN {schema}.derived_session session ON session.id = relation.derived_id
		JOIN {schema}.generation_member member ON member.derived_id = session.id
		WHERE member.generation_id = $1 AND session.native_id = $2 AND relation.kind IN ('branch_parent', 'control_parent')`, func(ctx context.Context, connection *pgx.Conn, statement string) {
		rows, err := connection.Query(ctx, statement, generation, nativeID, root+string(filepath.Separator))
		if err != nil {
			fixture.t.Fatal(err)
		}
		if relations, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil {
			fixture.t.Fatal(err)
		}
	})
	slices.Sort(relations)
	return relations
}

func (fixture *scanFixture) checkReuse(step string, record scanRecord, read, reused int64) {
	fixture.t.Helper()
	if record.Retention.SessionsRead != read || record.Retention.SessionsReused != reused {
		fixture.t.Errorf("%s: read %d and reused %d sessions, want %d and %d", step, record.Retention.SessionsRead, record.Retention.SessionsReused, read, reused)
	}
}

func TestOMPScanRereadsSessionsWhoseParentsChange(t *testing.T) {
	fixture, root := ompScanFixture(t)
	transcript := func(relative string) string { return filepath.Join(root, "sessions", filepath.FromSlash(relative)) }
	session := func(id string) string { return fmt.Sprintf(`{"type":"session","version":3,"id":%q}`, id) }
	fork := func(id, parent string) string {
		return fmt.Sprintf(`{"type":"session","version":3,"id":%q,"parentSession":%q}`, id, transcript(parent))
	}
	create := func(files map[string]string) func() {
		return func() {
			for relative, id := range files {
				fixture.write(transcript(relative), session(id))
			}
		}
	}
	remove := func(files ...string) func() {
		return func() {
			for _, relative := range files {
				if err := os.Remove(transcript(relative)); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	fixture.write(transcript("a/tree.jsonl"), session("tree"))
	fixture.write(transcript("a/tree/Child/Child.Leaf.jsonl"), fork("leaf", "a/tree/Child.jsonl"))
	fixture.write(transcript("a/tree/Child/Child.Plain.jsonl"), session("plain"))
	fixture.write(transcript("a/fork.jsonl"), fork("fork", "b/origin.jsonl"))
	fixture.initialize()

	missing := map[string][]string{
		"leaf":  {"branch_parent session_native sessions/a/tree/Child.jsonl", "control_parent session_native sessions/a/tree/Child.jsonl"},
		"plain": {"control_parent session_native sessions/a/tree/Child.jsonl"},
		"fork":  {"branch_parent session_native sessions/b/origin.jsonl"},
	}
	unique := map[string][]string{
		"leaf":  {"branch_parent session sessions/a/tree/Child.jsonl", "branch_parent session_native child", "control_parent session_native child"},
		"plain": {"control_parent session_native child"},
		"fork":  {"branch_parent session sessions/b/origin.jsonl", "branch_parent session_native origin"},
	}
	ambiguous := map[string][]string{
		"leaf":  {"branch_parent session_native child", "control_parent session_native child"},
		"plain": {"control_parent session_native child"},
		"fork":  {"branch_parent session_native origin"},
	}
	for _, step := range []struct {
		name         string
		change       func()
		read, reused int64
		want         map[string][]string
	}{
		{"parents missing", func() {}, 4, 0, missing},
		{"parents appear", create(map[string]string{"a/tree/Child.jsonl": "child", "b/origin.jsonl": "origin"}), 5, 1, unique},
		{"nothing changes", func() {}, 0, 6, unique},
		{"parent IDs become ambiguous", create(map[string]string{"a/tree/Copy.jsonl": "child", "c/copy.jsonl": "origin"}), 4, 4, ambiguous},
		{"parent IDs become unique again", remove("a/tree/Copy.jsonl", "c/copy.jsonl"), 2, 4, unique},
		{"parents disappear", remove("a/tree/Child.jsonl", "b/origin.jsonl"), 3, 1, missing},
	} {
		step.change()
		record := fixture.scan()
		for id, want := range step.want {
			if got := fixture.parentRelations(root, record.Generation, id); !slices.Equal(got, want) {
				t.Errorf("%s: parents of %s = %q, want %q", step.name, id, got, want)
			}
		}
		fixture.checkReuse(step.name, record, step.read, step.reused)
	}
}

func TestOMPScanDropsAParentSeenOnlyWhileItRan(t *testing.T) {
	fixture, root := ompScanFixture(t)
	parent := filepath.Join(root, "sessions", "a", "tree.jsonl")
	fixture.write(filepath.Join(root, "sessions", "a", "tree", "Child.jsonl"), fmt.Sprintf(`{"type":"session","version":3,"id":"child","parentSession":%q}`, parent))
	fixture.initialize()
	fixture.scanWhile(func() { fixture.write(parent, `{"type":"session","version":3,"id":"tree"}`) })
	if err := os.Remove(parent); err != nil {
		t.Fatal(err)
	}
	record := fixture.scan()
	want := []string{"branch_parent session_native sessions/a/tree.jsonl", "control_parent session_native sessions/a/tree.jsonl"}
	if got := fixture.parentRelations(root, record.Generation, "child"); !slices.Equal(got, want) {
		t.Errorf("parents = %q, want %q", got, want)
	}
	if again := fixture.scan(); again.Retention.SessionsReused != 1 {
		t.Errorf("unchanged scan = %+v, want the session reused", again.Retention)
	}
}

func TestOMPScanInvalidatesExternalEvidenceWithoutTranscriptChanges(t *testing.T) {
	fixture, root := ompScanFixture(t)
	payload := []byte{1, 2, 3}
	hash := fmt.Sprintf("%x", sha256.Sum256(payload))
	fixture.write(filepath.Join(root, "sessions", "a", "session.jsonl"), `{"type":"session","version":3,"id":"omp-scan","timestamp":"2026-10-01T00:00:00Z"}`, fmt.Sprintf(`{"type":"message","id":"u","parentId":null,"timestamp":"2026-10-01T01:00:00Z","message":{"role":"user","timestamp":1790816400000,"content":[{"type":"text","text":"omp_search_boundary"},{"type":"image","mimeType":"image/png","data":"blob:sha256:%s"}]}}`, hash))
	fixture.writeBytes(filepath.Join(root, "blobs", hash), payload)
	for _, args := range [][]string{{"catalog", "init", "--format", "json"}, {"scan", "--format", "json"}} {
		_, diagnostic, err := runRootCommand(fixture.configPath, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, diagnostic)
		}
	}
	warm, diagnostic, err := runRootCommand(fixture.configPath, "scan", "--format", "json")
	if err != nil {
		t.Fatalf("warm scan: %v %s", err, diagnostic)
	}
	var report struct {
		Retention retentionCounts `json:"retention"`
	}
	if err := json.Unmarshal([]byte(warm), &report); err != nil {
		t.Fatal(err)
	}
	if report.Retention.SessionsReused != 1 || report.Retention.SessionsRead != 0 {
		t.Fatalf("unchanged not reused: %s", warm)
	}
	if err := os.Remove(filepath.Join(root, "blobs", hash)); err != nil {
		t.Fatal(err)
	}
	changed, diagnostic, err := runRootCommand(fixture.configPath, "scan", "--format", "json")
	if err != nil {
		t.Fatalf("missing scan: %v %s", err, diagnostic)
	}
	if err := json.Unmarshal([]byte(changed), &report); err != nil {
		t.Fatal(err)
	}
	if report.Retention.SessionsRead != 1 || report.Retention.SessionsReused != 0 {
		t.Fatalf("external deletion reused stale revision: %s", changed)
	}
	connection, err := pgx.Connect(context.Background(), fixture.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close(context.Background())
	var total, available int
	if err := connection.QueryRow(context.Background(), "SELECT count(*),count(external_snapshot_hash) FROM "+pgx.Identifier{fixture.schema}.Sanitize()+".session_revision").Scan(&total, &available); err != nil {
		t.Fatal(err)
	}
	if total != 2 || available != 1 {
		t.Fatalf("missing payload overwrote retained evidence: total=%d available=%d", total, available)
	}
	if err := os.WriteFile(filepath.Join(root, "blobs", hash), payload, 0o600); err != nil {
		t.Fatal(err)
	}
	_, diagnostic, err = runRootCommand(fixture.configPath, "scan", "--format", "json")
	if err != nil {
		t.Fatalf("returned blob scan: %v %s", err, diagnostic)
	}
	answer, diagnostic, err := runRootCommand(fixture.configPath, "search", "--mode", "literal", "omp_search_boundary", "--format", "json")
	if err != nil {
		t.Fatalf("OMP search: %v %s", err, diagnostic)
	}
	var result struct {
		Results []struct {
			Session struct {
				Harness string `json:"harness"`
			} `json:"session"`
		} `json:"results"`
	}
	if err := json.Unmarshal([]byte(answer), &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Results) != 1 || result.Results[0].Session.Harness != "omp" {
		t.Fatalf("wrong OMP search answer: %s", answer)
	}
}
