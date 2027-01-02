package omp

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	sessionio "github.com/nikitatsym/agent-session-io"
)

func toolResult(id, text, details string) string {
	return fmt.Sprintf(`{"type":"message","id":%q,"parentId":null,"message":{"role":"toolResult","toolCallId":%[1]q,"toolName":"bash","content":[{"type":"text","text":%q}],"details":%s}}`, id, text, details)
}

func TestSpilledOutputsFollowMetadataAndJobNotices(t *testing.T) {
	records := []string{`{"type":"session","version":3,"id":"leaf"}`}
	followed := map[string]string{}
	add := func(number int, record string) {
		records = append(records, record)
		followed[fmt.Sprintf("local://%d.log", number)] = fmt.Sprintf("sessions/a/tree/local/%d.log", number)
	}
	number := 0
	for _, meta := range []string{`{"truncation":{"artifactId":"%d"}}`, `{"limits":{"columnTruncated":{"artifactId":"%d"}}}`, `{"minimized":{"artifactId":"%d"}}`} {
		for _, details := range []string{`{"meta":%s}`, `{"xdev":{"inner":{"meta":%s}}}`, `{"jobs":[{},{"meta":%s}]}`, `{"toolCommands":[{"inner":{"meta":%s}}]}`} {
			number++
			details = fmt.Sprintf(details, fmt.Sprintf(meta, number))
			text := fmt.Sprintf("cut\n[Use local://%d.log:raw:1-9 for the rest]", number)
			switch number % 3 {
			case 0:
				add(number, toolResult(fmt.Sprint(number), text, details))
			case 1:
				add(number, fmt.Sprintf(`{"type":"custom_message","id":"%d","parentId":null,"customType":"async-result","content":%q,"details":%s}`, number, text, details))
			default:
				add(number, fmt.Sprintf(`{"type":"custom","id":"%d","parentId":null,"customType":"job_result","data":{"result":{"content":[{"type":"text","text":%q}],"details":%s}}}`, number, text, details))
			}
		}
	}
	number++
	add(number, fmt.Sprintf(`{"type":"message","id":"%d","parentId":null,"message":{"role":"bashExecution","output":"cut\n[raw output: local://%[1]d.log:raw]","meta":{"minimized":{"artifactId":"%[1]d"}}}}`, number))
	notice := func(id, content string) string {
		return fmt.Sprintf(`{"type":"custom_message","id":%q,"parentId":null,"customType":"async-result","content":%s,"details":{"jobs":[{"jobId":"sh-1"}]}}`, id, content)
	}
	number++
	add(number, notice("notice", fmt.Sprintf(`"<system-notice>\ncut\nFull output: local://%d.log\n</system-notice>"`, number)))
	number++
	add(number, notice("parts", fmt.Sprintf(`[{"type":"text","text":"exit 0\nOutput: local://%d.log\n</system-notice>"}]`, number)))
	number++
	add(number, strings.Replace(toolResult("wait", fmt.Sprintf("completed\nFull output: local://%d.log\n", number), `{"op":"wait"}`), `"bash"`, `"wait"`, 1))
	number++
	add(number, fmt.Sprintf(`{"type":"message","id":"plain","parentId":null,"message":{"role":"toolResult","toolCallId":"plain","toolName":"wait","content":"completed\nOutput: local://%d.log"}}`, number))
	records = append(records,
		notice("inline", `"The report says: Full output: local://57.log, and names local://58.log"`),
		toolResult("quoted", "Full output: local://57.log", `{}`),
		`{"type":"message","id":"mention","parentId":null,"message":{"role":"user","content":"see local://1.log, local://50.log and local://notes.log"}}`,
		toolResult("listing", "- [50.log](local://50.log)", `{"meta":{"source":{"type":"internal","value":"local://"}}}`),
		toolResult("read", "[Use local://51.log for the rest of local://50.log]", `{"meta":{"truncation":{"artifactId":"51"},"source":{"type":"internal","value":"local://50.log"}}}`),
		toolResult("printed", "local://52.log", `{"cells":[{"views":[{"view":{"value":{"meta":{"truncation":{"artifactId":"52"}}}}}]}]}`),
		toolResult("artifact", "[Use artifact://53 for the rest]", `{"meta":{"truncation":{"artifactId":"53"}}}`),
		toolResult("path", "cut", `{"meta":{"truncation":{"artifactId":"../local/54"}}}`),
		toolResult("nested", "cut", `{"toolCommands":[{"inner":{"meta":{"truncation":{"artifactId":"55"}}}}]}`),
		toolResult("quoting", "a page about artifact://56 [Use local://56.log for the rest]", `{"meta":{"truncation":{"artifactId":"56"}}}`),
		toolResult("missing", "[Use local://60.log for the rest]", `{"meta":{"truncation":{"artifactId":"60"}}}`),
		`{"type":"message","id":"other","parentId":null,"message":{"role":"user","content":"local://1.logs"}}`,
	)
	for _, number := range []string{"51", "55", "56"} {
		followed["local://"+number+".log"] = "sessions/a/tree/local/" + number + ".log"
	}

	root := t.TempDir()
	writeFixture(t, root, "sessions/a/tree.jsonl", `{"type":"session","version":3,"id":"tree"}`+"\n")
	writeFixture(t, root, "sessions/a/tree/Child.jsonl", `{"type":"session","version":3,"id":"child"}`+"\n")
	writeFixture(t, root, "sessions/a/tree/Child/Child.Leaf.jsonl", strings.Join(records, "\n")+"\n")
	for file := range 60 {
		writeFixture(t, root, fmt.Sprintf("sessions/a/tree/local/%d.log", file), fmt.Sprintf("output %d", file))
	}
	writeFixture(t, root, "sessions/a/tree/Child/local/1.log", "a file of Child")
	writeFixture(t, root, "sessions/a/tree/Child/Child.Leaf/local/2.log", "a file of Child.Leaf")
	adapter := fixtureAdapter(t, root)
	var ref sessionio.SessionRef
	for _, candidate := range sessions(t, adapter) {
		if candidate.NativeID == "leaf" {
			ref = candidate
		}
	}
	read := map[string]string{}
	limitations := map[string][]string{}
	for _, item := range items(t, adapter, ref) {
		requireEncodable(t, item)
		observation := item.Observation
		if observation.NativeKind == "artifact" {
			read[observation.NativeKey] = observation.Locator.File.Path
			if want := "output " + strings.TrimSuffix(strings.TrimPrefix(observation.NativeKey, "local://"), ".log"); string(observation.Representation.Data) != want {
				t.Errorf("%s = %q, want %q", observation.NativeKey, observation.Representation.Data, want)
			}
		}
		for _, limitation := range observation.Limitations {
			limitations[observation.NativeKey] = append(limitations[observation.NativeKey], string(limitation.Kind)+" "+limitation.Detail)
		}
	}
	if !maps.Equal(read, followed) {
		t.Errorf("outputs read = %v, want %v", read, followed)
	}
	for id, want := range map[string][]string{
		"1":        {"external_payload local://1.log"},
		"notice":   {"external_payload local://14.log"},
		"parts":    {"external_payload local://15.log"},
		"wait":     {"external_payload local://16.log"},
		"plain":    {"external_payload local://17.log"},
		"inline":   nil,
		"quoted":   nil,
		"mention":  {"external_payload local://1.log"},
		"listing":  nil,
		"read":     {"external_payload local://51.log"},
		"printed":  nil,
		"artifact": {"missing_external_payload artifact://53"},
		"other":    nil,
		"path":     nil,
		"nested":   {"external_payload local://55.log"},
		"quoting":  {"missing_external_payload artifact://56", "external_payload local://56.log"},
		"missing":  {"missing_external_payload local://60.log"},
	} {
		if !slices.Equal(limitations[id], want) {
			t.Errorf("limitations of %s = %q, want %q", id, limitations[id], want)
		}
	}
}
