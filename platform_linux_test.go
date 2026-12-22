package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveToTrash(t *testing.T) {
	d := t.TempDir()
	t.Setenv("XDG_DATA_HOME", filepath.Join(d, "data"))
	for _, sub := range []string{"one", "two"} { // same name twice
		p := write(t, d, sub+"/a b.txt", []byte(sub), 0)
		if err := moveToTrash(p); err != nil {
			t.Fatal(err)
		}
		if exists(p) {
			t.Fatal("file still there")
		}
	}
	trash := filepath.Join(d, "data", "Trash")
	for name, want := range map[string]string{"a b.txt": "one", "a b.txt.2": "two"} {
		got, err := os.ReadFile(filepath.Join(trash, "files", name))
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v", name, got, err)
		}
		info, _ := os.ReadFile(filepath.Join(trash, "info", name+".trashinfo"))
		if !strings.Contains(string(info), want+"/a%20b.txt\n") {
			t.Errorf("info for %s: %s", name, info)
		}
	}
}
