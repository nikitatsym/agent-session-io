package codex

import (
	"context"

	sessionio "github.com/nikitatsym/agent-session-io"
	"github.com/nikitatsym/agent-session-io/internal/lineage"
	"github.com/nikitatsym/agent-session-io/internal/sourceio"
)

func (adapter *Adapter) refreshLineage(ctx context.Context, occurrences []occurrence) (*lineage.Index, error) {
	paths := make([]string, len(occurrences))
	for position, occurrence := range occurrences {
		paths[position] = occurrence.relative
	}
	known, err := adapter.lineage.Load().Refresh(paths, func(position int) (string, error) {
		stamp, err := adapter.listingStamp(occurrences[position])
		if err != nil {
			base := adapter.baseLocator(occurrences[position])
			return "", adapter.error("read", "", sourceErrorLocator(err, base), err)
		}
		return stamp, nil
	}, func(position int, stamp string) (lineage.Session, error) {
		return adapter.readIdentity(ctx, occurrences[position], stamp)
	})
	if err != nil {
		return nil, err
	}
	adapter.lineage.Store(known)
	return known, nil
}

func (adapter *Adapter) readIdentity(ctx context.Context, occurrence occurrence, stamp string) (lineage.Session, error) {
	metadata := listingMetadata{}
	generation, err := adapter.openWithObserver(ctx, occurrence, "read", "", func(record sourceio.JSONLRecord) error {
		if err := adapter.observeListing(&metadata, occurrence, record); err != nil {
			return err
		}
		return lineage.ErrHeaderRead
	})
	if lineage.OnlyHeaderRead(err) {
		nativeID := metadata.header.meta.ID
		return lineage.Session{Stamp: stamp, NativeID: nativeID, ID: adapter.sessionID(occurrence, nativeID)}, nil
	}
	if err != nil {
		return lineage.Session{}, err
	}
	return lineage.Session{Stamp: stamp}, generation.Close()
}

// A scan reuses the stored parent relation if the revision matches.
func resolveForkParent(known *lineage.Index, ref *sessionio.SessionRef) sessionio.SessionID {
	target := forkTarget(*ref)
	if target == "" {
		return ""
	}
	parent := known.OnlyOther(target, ref.ID)
	ref.DiscoveryRevision = sessionio.DiscoveryRevision(sourceio.DerivedID("discovery", string(ref.DiscoveryRevision), string(parent)))
	return parent
}

func forkTarget(ref sessionio.SessionRef) string {
	for _, hint := range ref.Native.Relationships {
		if hint.Kind == sessionio.NativeRelationshipKindForkParent {
			return hint.TargetNativeID
		}
	}
	return ""
}
