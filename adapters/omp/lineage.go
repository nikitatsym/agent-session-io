package omp

import (
	"context"
	"crypto/sha256"
	"io"
	"path/filepath"
	"strings"

	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/lineage"
)

func (adapter *Adapter) refreshLineage(ctx context.Context, relatives []string) (*lineage.Index, error) {
	paths := make([]string, len(relatives))
	for position, relative := range relatives {
		paths[position] = filepath.Join(adapter.root, filepath.FromSlash(relative))
	}
	known, err := adapter.lineage.Load().Refresh(paths, func(position int) (string, error) {
		stamp, err := adapter.transcriptStamp(relatives[position])
		if err != nil {
			return "", adapter.readerError("read", "", adapter.locator(relatives[position]), err)
		}
		return stamp, nil
	}, func(position int, stamp string) (lineage.Session, error) {
		state, err := adapter.open(ctx, relatives[position], stamp, true)
		if err != nil || state == nil {
			return lineage.Session{Stamp: stamp}, err
		}
		return lineage.Session{Stamp: stamp, NativeID: state.session.NativeID, ID: state.session.ID}, nil
	})
	if err != nil {
		return nil, err
	}
	adapter.lineage.Store(known)
	return known, nil
}

// A scan reuses the stored parent relations if the revision matches.
func resolveParents(known *lineage.Index, ref *sessionio.SessionRef) (forkParent sessionio.SessionID, unknownPaths int) {
	revision := sha256.New()
	_, _ = io.WriteString(revision, string(ref.DiscoveryRevision))
	for index := range ref.Native.Relationships {
		hint := &ref.Native.Relationships[index]
		if path := hint.TargetNativeID; filepath.IsAbs(path) || strings.ContainsAny(path, `/\`) {
			if !filepath.IsAbs(path) {
				path = filepath.Join(ref.Occurrence.Locator.File.Root, filepath.FromSlash(path))
			}
			if nativeID := known.NativeID(filepath.Clean(path)); nativeID != "" {
				hint.TargetNativeID = nativeID
			} else {
				unknownPaths++
			}
		}
		_, _ = io.WriteString(revision, "\x00"+string(hint.Kind)+"\x00"+hint.TargetNativeID)
		if hint.Kind == sessionio.NativeRelationshipKindForkParent {
			forkParent = known.OnlyOther(hint.TargetNativeID, ref.ID)
		}
	}
	_, _ = io.WriteString(revision, "\x00"+string(forkParent))
	ref.DiscoveryRevision = revisionToken(revision)
	return forkParent, unknownPaths
}
