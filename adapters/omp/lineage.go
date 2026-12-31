package omp

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/fileid"
)

// A path identifies one transcript, but copies can share a native ID.
type lineage struct {
	transcripts map[string]identity
	sessions    map[string][]sessionio.SessionID
}

type identity struct {
	stamp    string
	nativeID string // Empty until the transcript has a complete session header.
	session  sessionio.SessionID
}

func newLineage(transcripts map[string]identity) *lineage {
	known := &lineage{transcripts: transcripts, sessions: make(map[string][]sessionio.SessionID, len(transcripts))}
	for _, transcript := range transcripts {
		if transcript.nativeID != "" {
			known.sessions[transcript.nativeID] = append(known.sessions[transcript.nativeID], transcript.session)
		}
	}
	return known
}

// A caller can keep a session reference while parents appear, change, or disappear.
func (adapter *Adapter) refreshLineage(ctx context.Context, paths []string) (*lineage, error) {
	adapter.mu.RLock()
	known := adapter.lineage
	adapter.mu.RUnlock()
	transcripts := make(map[string]identity, len(paths))
	changed := len(paths) != len(known.transcripts)
	for _, relative := range paths {
		path := filepath.Join(adapter.root, filepath.FromSlash(relative))
		transcript, found := known.transcripts[path]
		stamp, err := fileid.Stamp(path)
		if errors.Is(err, os.ErrNotExist) {
			// Deleted after discovery.
			changed = true
			continue
		}
		if err != nil {
			return nil, adapter.readerError("read", "", adapter.locator(relative), err)
		}
		if !found || transcript.stamp != stamp {
			changed = true
			transcript = identity{stamp: stamp}
			state, err := adapter.open(ctx, relative, stamp, true)
			if err != nil {
				return nil, err
			}
			if state != nil {
				transcript.nativeID, transcript.session = state.session.NativeID, state.session.ID
			}
		}
		transcripts[path] = transcript
	}
	if !changed {
		return known, nil
	}
	known = newLineage(transcripts)
	adapter.mu.Lock()
	adapter.lineage = known
	adapter.mu.Unlock()
	return known, nil
}

// A scan reuses the stored parent relations if the revision matches.
func (known *lineage) resolve(ref *sessionio.SessionRef) (forkParent sessionio.SessionID, unknownPaths int) {
	revision := sha256.New()
	_, _ = io.WriteString(revision, string(ref.DiscoveryRevision))
	for index := range ref.Native.Relationships {
		hint := &ref.Native.Relationships[index]
		if path := hint.TargetNativeID; filepath.IsAbs(path) || strings.ContainsAny(path, `/\`) {
			if !filepath.IsAbs(path) {
				path = filepath.Join(ref.Occurrence.Locator.File.Root, filepath.FromSlash(path))
			}
			if nativeID := known.transcripts[filepath.Clean(path)].nativeID; nativeID != "" {
				hint.TargetNativeID = nativeID
			} else {
				unknownPaths++
			}
		}
		_, _ = io.WriteString(revision, "\x00"+string(hint.Kind)+"\x00"+hint.TargetNativeID)
		if hint.Kind == sessionio.NativeRelationshipKindForkParent {
			forkParent = known.onlyOther(hint.TargetNativeID, ref.ID)
		}
	}
	_, _ = io.WriteString(revision, "\x00"+string(forkParent))
	ref.DiscoveryRevision = revisionToken(revision)
	return forkParent, unknownPaths
}

func (known *lineage) onlyOther(nativeID string, self sessionio.SessionID) sessionio.SessionID {
	var only sessionio.SessionID
	for _, id := range known.sessions[nativeID] {
		if id == self {
			continue
		}
		if only != "" {
			return ""
		}
		only = id
	}
	return only
}
