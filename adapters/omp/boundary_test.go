package omp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"testing"

	sessionio "github.com/nikitatsym/agent-session-io"
)

func TestRecordsPreserveNumbersOutsideFloat64Range(t *testing.T) {
	root := t.TempDir()
	records := []string{
		`{"type":"session","version":3,"id":"numbers"}`,
		`{"type":"custom","id":"plain","parentId":null,"customType":"x","data":1e999}`,
		`{"type":"custom","id":"referring","parentId":"plain","customType":"x","data":[1e999,"agent://Peer"]}`,
	}
	writeFixture(t, root, "sessions/a/file.jsonl", strings.Join(records, "\n")+"\n")
	adapter := fixtureAdapter(t, root)
	read := items(t, adapter, sessions(t, adapter)[0])
	if len(read) != len(records) {
		t.Fatalf("read %d records, want %d", len(read), len(records))
	}
	for index, item := range read {
		if string(item.Observation.Representation.Data) != records[index] {
			t.Fatalf("record = %s, want %s", item.Observation.Representation.Data, records[index])
		}
		requireEncodable(t, item)
	}
	if limitations := read[2].Observation.Limitations; len(limitations) != 1 || limitations[0].Detail != "agent://Peer" {
		t.Fatalf("limitations = %+v, want one for missing agent://Peer", limitations)
	}
}

func TestLiteralAndEscapedTruncationNotices(t *testing.T) {
	root := t.TempDir()
	writeFixture(t, root, "sessions/a/file.jsonl", strings.Join([]string{
		`{"type":"session","version":3,"id":"truncated"}`,
		`{"type":"custom","id":"literal","parentId":null,"customType":"x","data":"kept\n[Session persistence truncated large content]"}`,
		`{"type":"custom","id":"escaped","parentId":"literal","customType":"x","data":"\u005bSession persistence truncated large content]"}`,
		`{"type":"custom","id":"complete","parentId":"escaped","customType":"x","data":"kept"}`,
	}, "\n")+"\n")
	adapter := fixtureAdapter(t, root)
	truncated := map[string]bool{}
	for _, item := range items(t, adapter, sessions(t, adapter)[0]) {
		for _, limitation := range item.Observation.Limitations {
			truncated[item.Observation.NativeKey] = limitation.Kind == sessionio.LimitationKindUpstreamTruncation
		}
	}
	if want := map[string]bool{"literal": true, "escaped": true}; !maps.Equal(truncated, want) {
		t.Fatalf("truncated records = %v, want %v", truncated, want)
	}
}

func TestBlobIntegrityAndMalformedParentEvidence(t *testing.T) {
	t.Run("blob integrity", func(t *testing.T) {
		root := t.TempDir()
		hash := fmt.Sprintf("%x", sha256.Sum256([]byte("expected")))
		writeFixture(t, root, "blobs/"+hash, "corrupt")
		writeFixture(t, root, "sessions/a/file.jsonl", `{"type":"session","version":3,"id":"integrity"}`+"\n"+fmt.Sprintf(`{"type":"message","id":"u","parentId":null,"message":{"role":"user","content":[{"type":"image","data":"blob:sha256:%s"}]}}`+"\n", hash))
		_, err := fixtureAdapter(t, root).Sessions(context.Background(), sessionio.SessionRequest{})
		if err == nil || !strings.Contains(err.Error(), "fails its SHA-256 content address") {
			t.Fatalf("corrupt content accepted: %v", err)
		}
	})
	t.Run("malformed parent", func(t *testing.T) {
		root := t.TempDir()
		body := `{"type":"session","version":3,"id":"parent"}` + "\n" + `{"type":"custom","id":"entry","parentId":7,"customType":"opaque"}` + "\n"
		writeFixture(t, root, "sessions/a/file.jsonl", body)
		adapter := fixtureAdapter(t, root)
		read := items(t, adapter, sessions(t, adapter)[0])
		item := read[1]
		if len(item.Diagnostics) != 1 || item.Diagnostics[0].Cause == nil || item.Diagnostics[0].Locator.File.Record == nil || *item.Diagnostics[0].Locator.File.Record != 2 {
			t.Fatal("malformed parent lost diagnostic/source context")
		}
		var cause *json.UnmarshalTypeError
		if !errors.As(item.Diagnostics[0].Cause, &cause) || !strings.Contains(item.Diagnostics[0].Message, cause.Error()) {
			t.Fatal("malformed parent diagnostic lost the original typed cause or its emitted text")
		}
		var output bytes.Buffer
		if err := sessionio.WriteJSON(&output, sessionio.Producer{Name: "fixture", Version: "test"}, []sessionio.Record{{Kind: sessionio.RecordKindReadItem, ReadItem: &item}}); err != nil {
			t.Fatal(err)
		}
		var document struct {
			Records []struct {
				ReadItem sessionio.ReadItem `json:"read_item"`
			} `json:"records"`
		}
		if err := json.Unmarshal(output.Bytes(), &document); err != nil {
			t.Fatal(err)
		}
		if len(document.Records) != 1 || len(document.Records[0].ReadItem.Diagnostics) != 1 || !strings.Contains(document.Records[0].ReadItem.Diagnostics[0].Message, cause.Error()) {
			t.Fatal("machine output dropped the malformed parent cause")
		}
		if string(item.Observation.Representation.Data) != strings.TrimSuffix(strings.Split(body, "\n")[1], "\n") {
			t.Fatal("malformed parent raw observation changed")
		}
		for _, relation := range item.Relations {
			if relation.Kind == sessionio.RelationKindReplyTo {
				t.Fatal("malformed parent invented a relation")
			}
		}
	})
}
