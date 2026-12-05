// Package auth はユーザー、OIDC ログイン、ブラウザセッション、OPDS 用アプリパスワードを扱う。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base32"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound は対象が存在しない。
var ErrNotFound = errors.New("not found")

// ErrInvalidCredentials は Basic 認証の失敗。
var ErrInvalidCredentials = errors.New("invalid credentials")

// User はサーバーの利用者。
type User struct {
	ID           int64
	OIDCSub      string
	Email        string
	DisplayName  string
	OPDSUsername string
}

// Store は認証関連の永続化。
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// NewStore creates a Store.
func NewStore(db *sql.DB) *Store { return &Store{db: db, now: time.Now} }

const userCols = `id, oidc_sub, email, display_name, opds_username`

func scanUser(row interface{ Scan(...any) error }) (*User, error) {
	var u User
	err := row.Scan(&u.ID, &u.OIDCSub, &u.Email, &u.DisplayName, &u.OPDSUsername)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &u, err
}

// GetUser はユーザーを ID で取得する。
func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE id = ?`, id))
}

// UpsertUser は OIDC の subject でユーザーを作成または更新する。
// 初回作成時に preferredUsername / email から OPDS 用ユーザー名を決める。
func (s *Store) UpsertUser(ctx context.Context, sub, email, displayName, preferredUsername string) (*User, error) {
	u, err := scanUser(s.db.QueryRowContext(ctx, `SELECT `+userCols+` FROM users WHERE oidc_sub = ?`, sub))
	switch {
	case err == nil:
		if _, err := s.db.ExecContext(ctx, `UPDATE users SET email = ?, display_name = ? WHERE id = ?`, email, displayName, u.ID); err != nil {
			return nil, err
		}
		u.Email, u.DisplayName = email, displayName
		return u, nil
	case !errors.Is(err, ErrNotFound):
		return nil, err
	}

	base := usernameBase(preferredUsername, email)
	for i := 1; i < 1000; i++ {
		name := base
		if i > 1 {
			name = fmt.Sprintf("%s-%d", base, i)
		}
		res, err := s.db.ExecContext(ctx, `INSERT INTO users (oidc_sub, email, display_name, opds_username, created_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT (opds_username) DO NOTHING`, sub, email, displayName, name, s.now().Unix())
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 1 {
			id, err := res.LastInsertId()
			if err != nil {
				return nil, err
			}
			return &User{ID: id, OIDCSub: sub, Email: email, DisplayName: displayName, OPDSUsername: name}, nil
		}
	}
	return nil, errors.New("could not allocate a unique username")
}

var usernameInvalid = regexp.MustCompile(`[^a-z0-9._-]+`)

func usernameBase(preferred, email string) string {
	for _, c := range []string{preferred, strings.SplitN(email, "@", 2)[0]} {
		c = strings.Trim(usernameInvalid.ReplaceAllString(strings.ToLower(c), "-"), "-.")
		if len(c) > 32 {
			c = c[:32]
		}
		if c != "" {
			return c
		}
	}
	return "user"
}

// AppPassword はアプリパスワードのメタ情報 (平文は保持しない)。
type AppPassword struct {
	ID         int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// generatePassword は 160bit の乱数を 4 文字区切りの base32 (小文字) で返す。
func generatePassword() (string, error) {
	b := make([]byte, 20)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	s := strings.ToLower(b32.EncodeToString(b)) // 32 文字
	var parts []string
	for i := 0; i < len(s); i += 4 {
		parts = append(parts, s[i:i+4])
	}
	return strings.Join(parts, "-"), nil
}

// hashPassword は区切りや大文字小文字の違いを吸収してハッシュする。
// 高エントロピーな乱数なので低速ハッシュは不要。
func hashPassword(pw string) []byte {
	norm := strings.ToLower(strings.NewReplacer("-", "", " ", "").Replace(pw))
	h := sha256.Sum256([]byte("opds-app-password:" + norm))
	return h[:]
}

// CreateAppPassword はアプリパスワードを発行し、平文を返す (以後は取得できない)。
func (s *Store) CreateAppPassword(ctx context.Context, userID int64, name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "ComicShare"
	}
	if len([]rune(name)) > 64 {
		return "", errors.New("name is too long")
	}
	pw, err := generatePassword()
	if err != nil {
		return "", err
	}
	if _, err := s.db.ExecContext(ctx, `INSERT INTO app_passwords (user_id, name, hash, created_at) VALUES (?, ?, ?, ?)`,
		userID, name, hashPassword(pw), s.now().Unix()); err != nil {
		return "", err
	}
	return pw, nil
}

// ListAppPasswords は有効なアプリパスワードの一覧を返す。
func (s *Store) ListAppPasswords(ctx context.Context, userID int64) ([]AppPassword, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, created_at, last_used_at FROM app_passwords
		WHERE user_id = ? AND revoked_at IS NULL ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AppPassword
	for rows.Next() {
		var p AppPassword
		var created int64
		var last sql.NullInt64
		if err := rows.Scan(&p.ID, &p.Name, &created, &last); err != nil {
			return nil, err
		}
		p.CreatedAt = time.Unix(created, 0)
		if last.Valid {
			t := time.Unix(last.Int64, 0)
			p.LastUsedAt = &t
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RevokeAppPassword はアプリパスワードを失効させる。
func (s *Store) RevokeAppPassword(ctx context.Context, userID, id int64) error {
	res, err := s.db.ExecContext(ctx, `UPDATE app_passwords SET revoked_at = ? WHERE user_id = ? AND id = ? AND revoked_at IS NULL`,
		s.now().Unix(), userID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// VerifyAppPassword は OPDS ユーザー名とアプリパスワードを検証する。
func (s *Store) VerifyAppPassword(ctx context.Context, username, password string) (*User, error) {
	if username == "" || password == "" {
		return nil, ErrInvalidCredentials
	}
	var u User
	var pwID int64
	var last sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.oidc_sub, u.email, u.display_name, u.opds_username, p.id, p.last_used_at
		FROM app_passwords p JOIN users u ON u.id = p.user_id
		WHERE p.hash = ? AND p.revoked_at IS NULL AND u.opds_username = ?`,
		hashPassword(password), strings.ToLower(strings.TrimSpace(username))).
		Scan(&u.ID, &u.OIDCSub, &u.Email, &u.DisplayName, &u.OPDSUsername, &pwID, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrInvalidCredentials
	}
	if err != nil {
		return nil, err
	}
	// 書き込み頻度を抑えるため、最終使用日時は 5 分以上経過した場合のみ更新する。
	now := s.now().Unix()
	if !last.Valid || now-last.Int64 > 300 {
		// 失敗しても認証自体は成功として扱う。
		_, _ = s.db.ExecContext(ctx, `UPDATE app_passwords SET last_used_at = ? WHERE id = ?`, now, pwID)
	}
	return &u, nil
}

// Session はブラウザのログインセッション。
type Session struct {
	User *User
	CSRF string
}

func sessionKey(token string) string {
	h := sha256.Sum256([]byte(token))
	return hex.EncodeToString(h[:])
}

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(b32.EncodeToString(b)), nil
}

// CreateSession はセッションを作成し、Cookie に設定するトークンを返す。DB にはハッシュのみ保存する。
func (s *Store) CreateSession(ctx context.Context, userID int64, ttl time.Duration) (string, error) {
	token, err := randomToken()
	if err != nil {
		return "", err
	}
	csrf, err := randomToken()
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO sessions (id, user_id, csrf_token, expires_at) VALUES (?, ?, ?, ?)`,
		sessionKey(token), userID, csrf, s.now().Add(ttl).Unix())
	return token, err
}

// GetSession はトークンからセッションを取得する。
func (s *Store) GetSession(ctx context.Context, token string) (*Session, error) {
	if token == "" {
		return nil, ErrNotFound
	}
	var sess Session
	var u User
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.oidc_sub, u.email, u.display_name, u.opds_username, s.csrf_token
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.id = ? AND s.expires_at > ?`,
		sessionKey(token), s.now().Unix()).Scan(&u.ID, &u.OIDCSub, &u.Email, &u.DisplayName, &u.OPDSUsername, &sess.CSRF)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sess.User = &u
	return &sess, nil
}

// DeleteSession はセッションを削除する。
func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionKey(token))
	return err
}

// PurgeExpiredSessions は期限切れセッションを削除する。
func (s *Store) PurgeExpiredSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, s.now().Unix())
	return err
}
