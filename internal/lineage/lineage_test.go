package lineage

import (
	"errors"
	"fmt"
	"os"
	"testing"
)

func TestFailedCloseAfterTheHeaderIsAnError(t *testing.T) {
	read := fmt.Errorf("observe record 1: %w", ErrHeaderRead)
	if !OnlyHeaderRead(read) || OnlyHeaderRead(errors.Join(read, os.ErrClosed)) || OnlyHeaderRead(os.ErrClosed) {
		t.Fatal("OnlyHeaderRead must accept a wrapped ErrHeaderRead but reject a close error")
	}
}
