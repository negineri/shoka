package library

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/negineri/shoka/internal/smbfs"
	"github.com/negineri/shoka/internal/testutil/smbtest"
)

// 最小構成の PDF (pdfinfo / pdftoppm が修復して読める)。
const minimalPDF = "%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n" +
	"2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n" +
	"3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 200 300]>>endobj\n" +
	"4 0 obj<</Title(PDF Over SMB)/Author(Someone)>>endobj\n" +
	"trailer<</Root 1 0 R/Info 4 0 R/Size 5>>\n%%EOF\n"

// 実際の SMB 共有をスキャンし、メタデータ抽出・更新・削除・ダウンロードまでを確認する。
func TestSMBScanLifecycle(t *testing.T) {
	env := smbtest.Require(t)
	withPDF := true
	if _, err := exec.LookPath("pdfinfo"); err != nil {
		if os.Getenv("SHOKA_REQUIRE_SMB") == "1" {
			t.Fatal("pdfinfo is required")
		}
		withPDF = false
	}
	ctx := context.Background()
	base, dir := env.Subdir(t)
	epubPath := filepath.Join(dir, "漫画", "第1巻.epub")
	writeEPUB(t, epubPath, "SMB の本", "著者 A", "シリーズ", 1, true)
	if withPDF {
		smbtest.WriteFile(t, filepath.Join(dir, "docs", "doc.pdf"), []byte(minimalPDF))
	}

	e := newEnvWithDial(t, smbfs.DialSMB)
	c := env.ConfigFor(base)
	if err := e.svc.TestConnection(ctx, c); err != nil {
		t.Fatalf("TestConnection: %v", err)
	}
	bad := c
	bad.Password += "-wrong"
	if err := e.svc.TestConnection(ctx, bad); err == nil {
		t.Error("TestConnection with wrong password should fail")
	}
	id, err := e.svc.CreateSource(ctx, &Source{UserID: 1, Name: "smb", Host: c.Host, Port: c.Port, Share: c.Share,
		BasePath: c.BasePath, SMBUser: c.User, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	enc, _ := e.svc.SealPassword(id, c.Password)
	if err := e.svc.SetSourcePassword(ctx, 1, id, enc); err != nil {
		t.Fatal(err)
	}
	src, _ := e.svc.GetSource(ctx, 1, id)

	stats, err := e.svc.ScanSource(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	wantBooks := 1
	if withPDF {
		wantBooks = 2
	}
	if stats.Added != wantBooks || stats.Failed != 0 {
		t.Fatalf("stats = %+v", stats)
	}
	books, _, err := e.svc.ListBooks(ctx, 1, BookFilter{}, OrderTitle, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	byPath := map[string]*Book{}
	for _, b := range books {
		byPath[b.RelPath] = b
	}
	epub := byPath["漫画/第1巻.epub"]
	if epub == nil || epub.Title != "SMB の本" || !epub.HasCover || epub.Series == nil || epub.Authors[0].Name != "著者 A" {
		t.Fatalf("epub = %+v", epub)
	}
	if withPDF {
		pdf := byPath["docs/doc.pdf"]
		if pdf == nil || pdf.Title != "PDF Over SMB" || !pdf.HasCover {
			t.Fatalf("pdf = %+v", pdf)
		}
	}

	// ダウンロード経路 (OpenBook) で内容が一致し、Seek できること。
	want, _ := os.ReadFile(epubPath)
	f, err := e.svc.OpenBook(ctx, 1, epub)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(f)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("OpenBook content mismatch: %d bytes, %v", len(got), err)
	}
	if _, err := f.Seek(-4, io.SeekEnd); err != nil {
		t.Errorf("Seek: %v", err)
	}
	if err := f.Close(); err != nil {
		t.Errorf("OpenBook Close: %v", err)
	}

	// 他ユーザーからは開けない。
	if _, err := e.svc.OpenBook(ctx, 2, epub); err == nil {
		t.Error("OpenBook by another user should fail")
	}

	// 更新と削除が差分スキャンで反映されること。
	writeEPUB(t, epubPath, "改訂版", "著者 B", "", 0, false)
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(epubPath, future, future); err != nil {
		t.Fatal(err)
	}
	if withPDF {
		os.Remove(filepath.Join(dir, "docs", "doc.pdf"))
	}
	stats, err = e.svc.ScanSource(ctx, src)
	if err != nil {
		t.Fatal(err)
	}
	wantRemoved := 0
	if withPDF {
		wantRemoved = 1
	}
	if stats.Updated != 1 || stats.Removed != wantRemoved || stats.Added != 0 {
		t.Fatalf("rescan stats = %+v", stats)
	}
	b, err := e.svc.GetBook(ctx, 1, epub.ID)
	if err != nil || b.Title != "改訂版" || b.HasCover {
		t.Fatalf("updated book = %+v, %v", b, err)
	}
}
