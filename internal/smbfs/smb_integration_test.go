package smbfs_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/negineri/shoka/internal/smbfs"
	"github.com/negineri/shoka/internal/testutil/smbtest"
)

func TestSMBWalkAndRead(t *testing.T) {
	env := smbtest.Require(t)
	base, dir := env.Subdir(t)
	files := map[string][]byte{
		"top.epub":           []byte("top"),
		"漫画/シリーズ/第1巻.epub":   bytes.Repeat([]byte("0123456789"), 100_000), // 1MB (複数回の読み取りになる)
		"a/b/c/deep.pdf":     []byte("%PDF-deep"),
		"spaces in name.pdf": []byte("spaces"),
		".hidden/skip.epub":  []byte("x"),
		"@eaDir/skip.epub":   []byte("x"),
		"#recycle/skip.epub": []byte("x"),
		".DS_Store":          []byte("x"),
	}
	for p, data := range files {
		smbtest.WriteFile(t, filepath.Join(dir, filepath.FromSlash(p)), data)
	}

	ctx := context.Background()
	fs, err := smbfs.DialSMB(ctx, env.ConfigFor(base))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	var got []string
	sizes := map[string]int64{}
	if err := fs.Walk(ctx, func(e smbfs.Entry) error {
		got = append(got, e.RelPath)
		sizes[e.RelPath] = e.Size
		if e.ModTime.IsZero() {
			t.Errorf("%s: zero mtime", e.RelPath)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sort.Strings(got)
	want := []string{"a/b/c/deep.pdf", "spaces in name.pdf", "top.epub", "漫画/シリーズ/第1巻.epub"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("Walk = %v, want %v", got, want)
	}

	for _, p := range want {
		if sizes[p] != int64(len(files[p])) {
			t.Errorf("%s: size %d, want %d", p, sizes[p], len(files[p]))
		}
		f, err := fs.Open(p)
		if err != nil {
			t.Fatalf("Open(%s): %v", p, err)
		}
		data, err := io.ReadAll(f)
		if err != nil || !bytes.Equal(data, files[p]) {
			t.Errorf("%s: ReadAll = %d bytes, %v", p, len(data), err)
		}
		// ReadAt と Seek (Range 配信と zip の読み取りで使う)。
		if len(files[p]) > 4 {
			buf := make([]byte, 3)
			if _, err := f.ReadAt(buf, 2); err != nil || !bytes.Equal(buf, files[p][2:5]) {
				t.Errorf("%s: ReadAt = %q, %v", p, buf, err)
			}
			if _, err := f.Seek(1, io.SeekStart); err != nil {
				t.Errorf("%s: Seek: %v", p, err)
			}
			if _, err := io.ReadFull(f, buf); err != nil || !bytes.Equal(buf, files[p][1:4]) {
				t.Errorf("%s: Read after Seek = %q, %v", p, buf, err)
			}
		}
		f.Close()
	}

	if _, err := fs.Open("../outside"); err == nil {
		t.Error("Open should reject traversal")
	}
	if _, err := fs.Open("missing.epub"); err == nil {
		t.Error("Open of a missing file should fail")
	}
}

// 1 つのセッションを複数の goroutine から同時に使えること (スキャンのワーカーが並列に読む)。
func TestSMBConcurrentReads(t *testing.T) {
	env := smbtest.Require(t)
	base, dir := env.Subdir(t)
	const n = 16
	for i := range n {
		smbtest.WriteFile(t, filepath.Join(dir, fmt.Sprintf("f%02d.epub", i)), bytes.Repeat([]byte{byte(i)}, 256*1024))
	}
	fs, err := smbfs.DialSMB(context.Background(), env.ConfigFor(base))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := fs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
	}()

	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			f, err := fs.Open(fmt.Sprintf("f%02d.epub", i))
			if err != nil {
				t.Errorf("open %d: %v", i, err)
				return
			}
			defer f.Close()
			data, err := io.ReadAll(f)
			if err != nil || len(data) != 256*1024 || data[len(data)-1] != byte(i) {
				t.Errorf("read %d: %d bytes, %v", i, len(data), err)
			}
		})
	}
	wg.Wait()
}

func TestSMBDialErrors(t *testing.T) {
	env := smbtest.Require(t)
	base, dir := env.Subdir(t)
	smbtest.WriteFile(t, filepath.Join(dir, "file.epub"), []byte("x"))
	ctx := context.Background()

	cases := map[string]func(c *smbfs.Config){
		"wrong password":      func(c *smbfs.Config) { c.Password += "-wrong" },
		"missing share":       func(c *smbfs.Config) { c.Share = "no-such-share" },
		"missing base path":   func(c *smbfs.Config) { c.BasePath = base + "/missing" },
		"base path is a file": func(c *smbfs.Config) { c.BasePath = base + "/file.epub" },
		"base path traversal": func(c *smbfs.Config) { c.BasePath = "../" + base },
		"connection refused":  func(c *smbfs.Config) { c.Port = 1 },
	}
	if env.OtherShare != "" {
		cases["share of another user"] = func(c *smbfs.Config) { c.Share = env.OtherShare; c.BasePath = "" }
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			c := env.ConfigFor(base)
			mutate(&c)
			fs, err := smbfs.DialSMB(ctx, c)
			if err == nil {
				fs.Close()
				t.Fatal("DialSMB should fail")
			}
			t.Logf("error: %v", err)
		})
	}
}
