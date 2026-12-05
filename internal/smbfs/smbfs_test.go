package smbfs

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestCleanRel(t *testing.T) {
	cases := map[string]string{
		"":          "",
		"a/b":       "a/b",
		`a\b`:       "a/b",
		"/a//b/./c": "a/b/c",
		"comics/":   "comics",
	}
	for in, want := range cases {
		got, err := CleanRel(in)
		if err != nil || got != want {
			t.Errorf("CleanRel(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"..", "a/../../b", `a\..\b`} {
		if _, err := CleanRel(bad); err == nil {
			t.Errorf("CleanRel(%q) should fail", bad)
		}
	}
}

func TestLocalFS(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"a/x.epub", "b/c/y.pdf", ".hidden/z.epub", "@eaDir/w.pdf", "top.txt"} {
		full := filepath.Join(root, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte("data"), 0o644)
	}
	fs := LocalFS{Root: root}
	var got []string
	if err := fs.Walk(context.Background(), func(e Entry) error {
		got = append(got, e.RelPath)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	want := []string{"a/x.epub", "b/c/y.pdf", "top.txt"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	if _, err := fs.Open("../etc/passwd"); err == nil {
		t.Error("Open should reject traversal")
	}
	f, err := fs.Open("a/x.epub")
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}
