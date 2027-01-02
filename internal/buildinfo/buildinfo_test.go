package buildinfo

import (
	"os"
	"strings"
	"testing"
)

func TestIdentityNamesTheExecutableUnlessTheCommitIsEnough(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for info, named := range map[Info]bool{
		{Version: "1.0", Commit: "aaaa"}:              false,
		{Version: "1.0", Commit: "aaaa", Dirty: true}: true,
		{Version: "1.0"}:                              true,
	} {
		identity, err := info.Identity()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(identity, "1.0 "+info.Commit) || strings.Contains(identity, executable) != named {
			t.Errorf("identity of %+v = %q", info, identity)
		}
	}
}

func TestCurrentUsesLinkerValues(t *testing.T) {
	previousVersion, previousCommit, previousDate := version, commit, date
	t.Cleanup(func() {
		version, commit, date = previousVersion, previousCommit, previousDate
	})

	version = "0.1.2"
	commit = "0123456789abcdef"
	date = "2026-07-24T12:00:00Z"

	got := Current()
	if got.Version != version {
		t.Fatalf("version = %q, want %q", got.Version, version)
	}
	if got.Commit != commit {
		t.Fatalf("commit = %q, want %q", got.Commit, commit)
	}
	if got.Date != date {
		t.Fatalf("date = %q, want %q", got.Date, date)
	}
}
