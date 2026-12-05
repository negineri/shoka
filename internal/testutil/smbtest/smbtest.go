// Package smbtest は実際の SMB サーバーを使う結合テストの共通処理を提供する。
//
// 接続先は環境変数で指定する。未設定ならテストをスキップし、SHOKA_REQUIRE_SMB=1 の場合は失敗させる。
//
//	SHOKA_SMB_TEST_HOST, SHOKA_SMB_TEST_PORT (既定 445)
//	SHOKA_SMB_TEST_USER, SHOKA_SMB_TEST_PASSWORD
//	SHOKA_SMB_TEST_SHARE        テストユーザーが読める共有名
//	SHOKA_SMB_TEST_DIR          その共有の実体ディレクトリ (テストがフィクスチャを書き込む)
//	SHOKA_SMB_TEST_OTHER_SHARE  テストユーザーには権限のない共有名 (任意)
package smbtest

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/negineri/shoka/internal/smbfs"
)

// Env は結合テストの接続先。
type Env struct {
	Config     smbfs.Config // BasePath は空
	Dir        string
	OtherShare string
}

// Require は環境変数から接続先を読み込む。未設定ならスキップ (SHOKA_REQUIRE_SMB=1 なら失敗) する。
func Require(t *testing.T) *Env {
	t.Helper()
	e := &Env{
		Config: smbfs.Config{
			Host:     os.Getenv("SHOKA_SMB_TEST_HOST"),
			Share:    os.Getenv("SHOKA_SMB_TEST_SHARE"),
			User:     os.Getenv("SHOKA_SMB_TEST_USER"),
			Password: os.Getenv("SHOKA_SMB_TEST_PASSWORD"),
			Port:     445,
		},
		Dir:        os.Getenv("SHOKA_SMB_TEST_DIR"),
		OtherShare: os.Getenv("SHOKA_SMB_TEST_OTHER_SHARE"),
	}
	if p := os.Getenv("SHOKA_SMB_TEST_PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil {
			t.Fatalf("SHOKA_SMB_TEST_PORT: %v", err)
		}
		e.Config.Port = n
	}
	if e.Config.Host == "" || e.Config.Share == "" || e.Config.User == "" || e.Dir == "" {
		if os.Getenv("SHOKA_REQUIRE_SMB") == "1" {
			t.Fatal("SMB integration test environment is not configured (SHOKA_REQUIRE_SMB=1)")
		}
		t.Skip("SMB integration test environment is not configured; set SHOKA_SMB_TEST_* to run")
	}
	return e
}

// Subdir は共有内にテスト専用のディレクトリを作り、その共有内パスと実体パスを返す。
// テスト終了時に削除する。
func (e *Env) Subdir(t *testing.T) (basePath, local string) {
	t.Helper()
	local, err := os.MkdirTemp(e.Dir, "test-")
	if err != nil {
		t.Fatal(err)
	}
	// Samba のユーザー (別 UID) から読めるようにする。
	if err := os.Chmod(local, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(local) })
	return filepath.Base(local), local
}

// WriteFile は共有の実体ディレクトリにファイルを書き込む (親ディレクトリも作成する)。
func WriteFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// ConfigFor は basePath を設定した接続設定を返す。
func (e *Env) ConfigFor(basePath string) smbfs.Config {
	c := e.Config
	c.BasePath = basePath
	return c
}
