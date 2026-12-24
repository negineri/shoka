package library

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Source は SMB の格納先設定。
type Source struct {
	ID             int64
	UserID         int64
	Name           string
	Host           string
	Port           int
	Share          string
	BasePath       string
	SMBUser        string
	SMBDomain      string
	PasswordEnc    []byte
	Enabled        bool
	LastScanAt     *time.Time
	LastScanStatus string
	LastError      string
	CreatedAt      time.Time
	BookCount      int
}

const sourceCols = `s.id, s.user_id, s.name, s.host, s.port, s.share, s.base_path, s.smb_user, s.smb_domain,
	s.smb_password_enc, s.enabled, s.last_scan_at, s.last_scan_status, s.last_error, s.created_at,
	(SELECT COUNT(*) FROM books b WHERE b.source_id = s.id)`

func scanSource(row scanner) (*Source, error) {
	var s Source
	var lastScan sql.NullInt64
	var created int64
	if err := row.Scan(&s.ID, &s.UserID, &s.Name, &s.Host, &s.Port, &s.Share, &s.BasePath, &s.SMBUser,
		&s.SMBDomain, &s.PasswordEnc, &s.Enabled, &lastScan, &s.LastScanStatus, &s.LastError, &created, &s.BookCount); err != nil {
		return nil, err
	}
	s.LastScanAt = timePtr(lastScan)
	s.CreatedAt = time.Unix(created, 0)
	return &s, nil
}

// ListSources はユーザーのソース一覧を返す。
func (st *Store) ListSources(ctx context.Context, userID int64) ([]*Source, error) {
	return queryAll(ctx, st.db, scanSource, `SELECT `+sourceCols+` FROM sources s WHERE s.user_id = ? ORDER BY s.id`, userID)
}

// EnabledSources は全ユーザーの有効なソースを返す (定期スキャン用)。
func (st *Store) EnabledSources(ctx context.Context) ([]*Source, error) {
	return queryAll(ctx, st.db, scanSource, `SELECT `+sourceCols+` FROM sources s WHERE s.enabled = 1 ORDER BY s.id`)
}

// GetSource はユーザーのソースを 1 件返す。
func (st *Store) GetSource(ctx context.Context, userID, id int64) (*Source, error) {
	s, err := scanSource(st.db.QueryRowContext(ctx, `SELECT `+sourceCols+` FROM sources s WHERE s.user_id = ? AND s.id = ?`, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return s, err
}

// CreateSource はソースを作成し ID を返す。PasswordEnc は ID に束縛して暗号化するため、
// 作成後に SetSourcePassword で設定する。
func (st *Store) CreateSource(ctx context.Context, s *Source) (int64, error) {
	res, err := st.db.ExecContext(ctx, `INSERT INTO sources
		(user_id, name, host, port, share, base_path, smb_user, smb_domain, smb_password_enc, enabled, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.UserID, s.Name, s.Host, s.Port, s.Share, s.BasePath, s.SMBUser, s.SMBDomain, []byte{}, s.Enabled, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateSource は接続設定を更新する (パスワードは別途)。
func (st *Store) UpdateSource(ctx context.Context, s *Source) error {
	return expectOne(st.db.ExecContext(ctx, `UPDATE sources SET name = ?, host = ?, port = ?, share = ?, base_path = ?,
		smb_user = ?, smb_domain = ?, enabled = ? WHERE user_id = ? AND id = ?`,
		s.Name, s.Host, s.Port, s.Share, s.BasePath, s.SMBUser, s.SMBDomain, s.Enabled, s.UserID, s.ID))
}

// SetSourcePassword は暗号化済みパスワードを保存する。
func (st *Store) SetSourcePassword(ctx context.Context, userID, id int64, enc []byte) error {
	return expectOne(st.db.ExecContext(ctx, `UPDATE sources SET smb_password_enc = ? WHERE user_id = ? AND id = ?`, enc, userID, id))
}

// DeleteSource はソースと配下の書籍を削除し、削除した書籍 ID を返す。
func (st *Store) DeleteSource(ctx context.Context, userID, id int64) ([]string, error) {
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	ids, err := queryAll(ctx, tx, scanString, `SELECT id FROM books WHERE user_id = ? AND source_id = ?`, userID, id)
	if err != nil {
		return nil, err
	}
	if err := expectOne(tx.ExecContext(ctx, `DELETE FROM sources WHERE user_id = ? AND id = ?`, userID, id)); err != nil {
		return nil, err
	}
	if err := cleanupOrphans(ctx, tx, userID); err != nil {
		return nil, err
	}
	return ids, tx.Commit()
}

// SetScanResult はスキャン結果を記録する。
func (st *Store) SetScanResult(ctx context.Context, sourceID int64, status, errMsg string) error {
	_, err := st.db.ExecContext(ctx, `UPDATE sources SET last_scan_at = ?, last_scan_status = ?, last_error = ? WHERE id = ?`,
		time.Now().Unix(), status, errMsg, sourceID)
	return err
}
