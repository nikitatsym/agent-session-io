// Package lineage resolves parent references within one source.
package lineage

import (
	"errors"
	"os"

	sessionio "github.com/nikitatsym/agent-session-io"
)

// ErrHeaderRead stops a transcript read after the session header.
var ErrHeaderRead = errors.New("session header read")

// OnlyHeaderRead reports whether ErrHeaderRead alone ended the read.
// A failed close is joined to the error that ended the read.
func OnlyHeaderRead(err error) bool {
	var joined interface{ Unwrap() []error }
	return errors.Is(err, ErrHeaderRead) && !errors.As(err, &joined)
}

// Session pairs a transcript's file stamp with its native and sessionio IDs.
type Session struct {
	Stamp    string
	NativeID string // Empty until the transcript has a complete session header.
	ID       sessionio.SessionID
}

// Index holds the sessions of one source. A path identifies one transcript, but
// copies can share a native ID.
type Index struct {
	sessions map[string]Session
	byNative map[string][]sessionio.SessionID
}

// New takes ownership of sessions, keyed by transcript path.
func New(sessions map[string]Session) *Index {
	index := &Index{sessions: sessions, byNative: make(map[string][]sessionio.SessionID, len(sessions))}
	for _, session := range sessions {
		if session.NativeID != "" {
			index.byNative[session.NativeID] = append(index.byNative[session.NativeID], session.ID)
		}
	}
	return index
}

// NativeID returns an empty string for a missing transcript or incomplete header.
func (index *Index) NativeID(path string) string { return index.sessions[path].NativeID }

// OnlyOther returns the unique match for nativeID excluding self, or an empty ID.
func (index *Index) OnlyOther(nativeID string, self sessionio.SessionID) sessionio.SessionID {
	var only sessionio.SessionID
	for _, id := range index.byNative[nativeID] {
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

// Refresh reads only new or changed transcripts. It returns the original index
// if the paths and stamps still match. Both callbacks take an index into paths.
func (index *Index) Refresh(paths []string, stamp func(position int) (string, error), read func(position int, stamp string) (Session, error)) (*Index, error) {
	sessions := make(map[string]Session, len(paths))
	changed := len(paths) != len(index.sessions)
	for position, path := range paths {
		current, err := stamp(position)
		if errors.Is(err, os.ErrNotExist) {
			// A transcript can disappear between discovery and the stamp check.
			changed = true
			continue
		}
		if err != nil {
			return nil, err
		}
		session, found := index.sessions[path]
		if !found || session.Stamp != current {
			changed = true
			if session, err = read(position, current); err != nil {
				return nil, err
			}
		}
		sessions[path] = session
	}
	if !changed {
		return index, nil
	}
	return New(sessions), nil
}
