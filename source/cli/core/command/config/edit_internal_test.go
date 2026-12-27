package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareCopyReadsTheResolvedFileOnceTheLinkLeadsElsewhere(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	resolved, other, temp := filepath.Join(dir, "a.yaml"), filepath.Join(dir, "b.yaml"), filepath.Join(dir, "copy.yaml")
	for file, content := range map[string]string{resolved: "name: a\n", other: "name: b\n"} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(other, path); err != nil {
		t.Skipf("cannot link: %v", err)
	}
	start, err := prepareCopy(Options[struct{ Name string }]{Path: path}, resolved, temp)
	if err != nil {
		t.Fatalf("prepareCopy: %v", err)
	}
	copied, err := os.ReadFile(temp)
	if err != nil {
		t.Fatal(err)
	}
	if want := "name: a\n"; string(start) != want || string(copied) != want {
		t.Errorf("prepareCopy returned %q and wrote %q, want %q twice", start, copied, want)
	}
}
