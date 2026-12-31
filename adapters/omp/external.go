package omp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/fileid"
	"github.com/nikitatsym/agent-session-io/internal/sourceio"
)

const truncationNotice = "[Session persistence truncated large content]"

var blobPattern = regexp.MustCompile(`^blob:sha256:([0-9a-f]{64})$`)
var artifactPattern = regexp.MustCompile(`(?:artifact://([0-9]+)|agent://([A-Za-z0-9_.-]+))`)

type externalPayload struct {
	reference string
	relative  string
	kind      string
	mediaType string
	hash      string
	info      os.FileInfo
	missing   bool
	oversized bool
}

// A JSON \u00XX escape can hide any character in a reference prefix.
func mayRefer(data []byte) bool {
	for _, hint := range [][]byte{[]byte("blob:"), []byte("artifact:"), []byte("agent:"), []byte(`\u00`)} {
		if bytes.Contains(data, hint) {
			return true
		}
	}
	return false
}

func (state *readState) indexExternal(data []byte, transcript string) error {
	if !mayRefer(data) {
		return nil
	}
	return walkRecord(data, func(text string) error {
		refs, err := nativeReferences(text)
		if err != nil {
			return err
		}
		for _, ref := range refs {
			if state.referenced[ref.text] {
				continue
			}
			state.referenced[ref.text] = true
			state.references = append(state.references, ref.text)
			candidates, err := state.adapter.locate(transcript, ref, state.revision)
			if err != nil {
				return err
			}
			if ref.blob != "" {
				if err := state.acquireExternal(ref.text, candidates[0], "blob", "application/octet-stream", ref.blob); err != nil {
					return err
				}
			} else if ref.agent != "" {
				if len(candidates) == 0 {
					candidates = []string{strings.TrimSuffix(transcript, ".jsonl") + "/" + ref.agent + ".md"}
				}
				for _, path := range candidates {
					media := "text/markdown"
					if strings.HasSuffix(path, ".json") {
						media = "application/json"
					}
					if err := state.acquireExternal(ref.text+":"+filepath.Base(path), path, "agent_output", media, ""); err != nil {
						return err
					}
				}
			} else {
				if len(candidates) > 1 {
					return fmt.Errorf("ambiguous OMP artifact reference %s", ref.text)
				}
				path := strings.TrimSuffix(transcript, ".jsonl") + "/" + ref.artifact + ".missing.log"
				if len(candidates) == 1 {
					path = candidates[0]
				}
				if err := state.acquireExternal(ref.text, path, "artifact", "text/plain", ""); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// A local artifact can replace a shared one without a change to the transcript.
func (adapter *Adapter) locate(transcript string, ref nativeReference, revision hash.Hash) ([]string, error) {
	paths := []string{"blobs/" + ref.blob}
	if ref.blob == "" {
		var err error
		if paths, err = adapter.artifactPaths(transcript, ref); err != nil {
			return nil, err
		}
	}
	_, _ = io.WriteString(revision, "\x00"+ref.text)
	for _, path := range paths {
		stamp, err := fileid.Stamp(filepath.Join(adapter.root, filepath.FromSlash(path)))
		if errors.Is(err, os.ErrNotExist) {
			stamp = "absent"
		} else if err != nil {
			return nil, err
		}
		_, _ = io.WriteString(revision, "\x00"+path+":"+stamp)
	}
	return paths, nil
}

func (adapter *Adapter) artifactPaths(transcript string, ref nativeReference) ([]string, error) {
	var paths []string
	for _, dir := range artifactDirectories(transcript) {
		entries, err := os.ReadDir(filepath.Join(adapter.root, filepath.FromSlash(dir)))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		for _, entry := range entries {
			if ref.agent != "" {
				if entry.Name() == ref.agent+".md" || entry.Name() == ref.agent+".json" {
					paths = append(paths, dir+"/"+entry.Name())
				}
			} else if strings.HasPrefix(entry.Name(), ref.artifact+".") && strings.HasSuffix(entry.Name(), ".log") {
				paths = append(paths, dir+"/"+entry.Name())
			}
		}
		if len(paths) != 0 {
			break
		}
	}
	return paths, nil
}

type nativeReference struct {
	text     string
	blob     string
	artifact string
	agent    string
}

// nativeReferences is the single parser for acquisition and limitation attachment, so both agree on reference boundaries.
func nativeReferences(text string) ([]nativeReference, error) {
	if strings.HasPrefix(text, "blob:") {
		match := blobPattern.FindStringSubmatch(text)
		if match == nil {
			return nil, fmt.Errorf("malformed OMP blob reference %q", text)
		}
		return []nativeReference{{text: text, blob: match[1]}}, nil
	}
	var refs []nativeReference
	for _, match := range artifactPattern.FindAllStringSubmatch(text, -1) {
		if match[1] != "" {
			refs = append(refs, nativeReference{text: match[0], artifact: match[1]})
			continue
		}
		// Trailing sentence punctuation is not part of an agent ID.
		agent := strings.TrimRight(match[2], ".")
		if agent == "" || strings.Contains(agent, "..") {
			continue
		}
		refs = append(refs, nativeReference{text: "agent://" + agent, agent: agent})
	}
	return refs, nil
}

func artifactDirectories(transcript string) []string {
	result := []string{strings.TrimSuffix(transcript, ".jsonl")}
	for dir := filepath.ToSlash(filepath.Dir(transcript)); strings.Count(dir, "/") >= 2; dir = filepath.ToSlash(filepath.Dir(dir)) {
		result = append(result, dir)
	}
	return result
}

func walkRecord(data []byte, visit func(string) error) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	// Scanning strings must not reject valid JSON numbers outside the float64 range.
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return err
	}
	return walkStrings(value, visit)
}

func walkStrings(value any, visit func(string) error) error {
	switch value := value.(type) {
	case string:
		return visit(value)
	case []any:
		for _, child := range value {
			if err := walkStrings(child, visit); err != nil {
				return err
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(value))
		for key := range value {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := walkStrings(value[key], visit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (state *readState) acquireExternal(reference, relative, kind, mediaType, expectedHash string) error {
	nativeReference := reference
	if kind == "agent_output" {
		nativeReference = strings.TrimSuffix(reference, ":"+filepath.Base(relative))
	}
	payload := &externalPayload{reference: nativeReference, relative: relative, kind: kind, mediaType: mediaType}
	state.external[reference] = payload
	state.externalOrder = append(state.externalOrder, reference)
	path := filepath.Join(state.adapter.root, filepath.FromSlash(relative))
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		payload.missing = true
		return nil
	}
	if err != nil {
		return fmt.Errorf("stat OMP external payload %s: %w", reference, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("OMP external payload %s is not a regular file", reference)
	}
	if state.adapter.maxRecordBytes != sourceio.UnlimitedRecordBytes && info.Size() > state.adapter.maxRecordBytes {
		payload.oversized = true
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	hash := sha256.New()
	count, readErr := io.CopyN(hash, file, info.Size())
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return errors.Join(readErr, closeErr)
	}
	if count != info.Size() {
		return errors.New("OMP external payload changed while acquiring")
	}
	payload.hash = hex.EncodeToString(hash.Sum(nil))
	if expectedHash != "" && payload.hash != expectedHash {
		return fmt.Errorf("OMP blob %s fails its SHA-256 content address", reference)
	}
	payload.info = info
	return nil
}

func (state *readState) limitations(data []byte) ([]sessionio.SourceLimitation, error) {
	if !mayRefer(data) && !bytes.Contains(data, []byte(truncationNotice)) {
		return nil, nil
	}
	var limitations []sessionio.SourceLimitation
	seen := map[string]bool{}
	err := walkRecord(data, func(text string) error {
		if strings.Contains(text, truncationNotice) && !seen["truncated"] {
			seen["truncated"] = true
			limitations = append(limitations, sessionio.SourceLimitation{Kind: sessionio.LimitationKindUpstreamTruncation, Detail: "OMP truncated content before persistence"})
		}
		refs, err := nativeReferences(text)
		if err != nil {
			return err
		}
		named := make(map[string]bool, len(refs))
		for _, ref := range refs {
			named[ref.text] = true
		}
		for _, reference := range state.externalOrder {
			native := state.external[reference].reference
			if !named[native] || seen[reference] {
				continue
			}
			seen[reference] = true
			kind := sessionio.LimitationKindExternalPayload
			switch {
			case state.external[reference].missing:
				kind = sessionio.LimitationKindMissingExternalPayload
			case state.external[reference].oversized:
				kind = sessionio.LimitationKindOversizedExternalPayload
			}
			limitations = append(limitations, sessionio.SourceLimitation{Kind: kind, Detail: native})
		}
		return nil
	})
	return limitations, err
}

func (state *readState) nextExternal(ctx context.Context) (sessionio.ReadItem, error) {
	for state.externalPosition < len(state.externalOrder) {
		if err := ctx.Err(); err != nil {
			return sessionio.ReadItem{}, err
		}
		payload := state.external[state.externalOrder[state.externalPosition]]
		state.externalPosition++
		if payload.missing || payload.oversized {
			continue
		}
		locator := state.adapter.locator(payload.relative)
		data, err := state.readExternal(payload)
		if err != nil {
			return sessionio.ReadItem{}, state.adapter.readerError("read", state.session.ID, locator, err)
		}
		locator.File.ByteRange = &sessionio.ByteRange{Start: 0, End: int64(len(data))}
		observation := sessionio.NativeObservation{ID: sessionio.ObservationID(sourceio.DerivedID("observation", string(state.session.ID), "external", payload.relative, payload.hash)), NativeKind: payload.kind, NativeKey: payload.reference, Locator: locator, Revision: sessionio.Revision{Kind: sessionio.RevisionKindFileSnapshot, Value: "sha256:" + payload.hash}, Representation: sessionio.NativeRepresentation{Capture: sessionio.CaptureKindByteExact, MediaType: payload.mediaType, Data: data}}
		item := sessionio.ReadItem{Session: state.session, Observation: observation}
		appendMarker(&item, payload.kind, payload.reference)
		return item, nil
	}
	return sessionio.ReadItem{}, io.EOF
}

func (state *readState) readExternal(payload *externalPayload) ([]byte, error) {
	path := filepath.Join(state.adapter.root, filepath.FromSlash(payload.relative))
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(payload.info, info) || info.Size() != payload.info.Size() || info.ModTime() != payload.info.ModTime() {
		return nil, errors.New("OMP external payload changed before emission")
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	data, readErr := io.ReadAll(io.LimitReader(file, payload.info.Size()))
	closeErr := file.Close()
	if readErr != nil || closeErr != nil {
		return nil, errors.Join(readErr, closeErr)
	}
	if int64(len(data)) != payload.info.Size() || digest(data) != payload.hash {
		return nil, errors.New("OMP external payload changed before emission")
	}
	return data, nil
}
