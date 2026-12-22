package main

import (
	"os"
	"testing"
)

// Opt in, because it leaves a small file in the real Recycle Bin.
func TestMoveToTrash(t *testing.T) {
	if os.Getenv("DUPFINDER_TEST_TRASH") == "" {
		t.Skip("set DUPFINDER_TEST_TRASH=1 to use the Recycle Bin")
	}
	p := write(t, t.TempDir(), "dupfinder-test.txt", []byte("safe to delete"), 0)
	if err := moveToTrash(p); err != nil {
		t.Fatal(err)
	}
	if exists(p) {
		t.Error("file still there")
	}
}
