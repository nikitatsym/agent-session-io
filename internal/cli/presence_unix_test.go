//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCanceledListCurrentReturnsNoSnapshot(t *testing.T) {
	for _, harness := range []string{"claude", "codex"} {
		t.Run(harness, func(t *testing.T) {
			fixture := newReadableListingFixture(t)
			directory := t.TempDir()
			ps := filepath.Join(directory, "ps")
			if err := os.WriteFile(ps, []byte("#!/bin/sh\n: > \"$0.ran\"\nexec sleep 60\n"), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", directory+string(os.PathListSeparator)+os.Getenv("PATH"))

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for ctx.Err() == nil {
					if _, err := os.Stat(ps + ".ran"); err == nil {
						cancel()
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			output, _, err := runRootCommandContext(
				ctx, fixture.configPath,
				"list", "--current", "--harness", harness, "--format", "json",
			)
			if !errors.Is(err, context.Canceled) || ExitCode(err) != exitRuntime {
				t.Errorf("error = %v, want the cancellation", err)
			}
			if output != "" {
				t.Errorf("stdout = %q, want no snapshot", output)
			}
		})
	}
}
