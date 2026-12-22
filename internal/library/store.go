// Package library はユーザー毎の書庫 (ソースと書籍) の永続化とスキャンを扱う。
// Store の書籍・ソース操作はすべて userID を必須引数に取り、他ユーザーのデータに触れないようにしている。
package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/meta"
)

// ErrNotFound は対象が存在しない (または他ユーザーのもの)。
var ErrNotFound = errors.New("not found")

// Store は SQLite 上の書庫データ。
type Store struct{ db *sql.DB }

// NewStore creates a Store.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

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

func scanSource(row interface{ Scan(...any) error }) (*Source, error) {
	var s Source
	var lastScan sql.NullInt64
	var created int64
	if err := row.Scan(&s.ID, &s.UserID, &s.Name, &s.Host, &s.Port, &s.Share, &s.BasePath, &s.SMBUser,
		&s.SMBDomain, &s.PasswordEnc, &s.Enabled, &lastScan, &s.LastScanStatus, &s.LastError, &created, &s.BookCount); err != nil {
		return nil, err
	}
	if lastScan.Valid {
		t := time.Unix(lastScan.Int64, 0)
		s.LastScanAt = &t
	}
	s.CreatedAt = time.Unix(created, 0)
	return &s, nil
}

// ListSources はユーザーのソース一覧を返す。
func (st *Store) ListSources(ctx context.Context, userID int64) ([]*Source, error) {
	rows, err := st.db.QueryContext(ctx, `SELECT `+sourceCols+` FROM sources s WHERE s.user_id = ? ORDER BY s.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Source
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// EnabledSources は全ユーザーの有効なソースを返す (定期スキャン用)。
func (st *Store) EnabledSources(ctx context.Context) ([]*Source, error) {
	rows, err := st.db.QueryContext(ctx, `SELECT `+sourceCols+` FROM sources s WHERE s.enabled = 1 ORDER BY s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Source
	for rows.Next() {
		s, err := scanSource(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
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
	ids, err := queryStrings(ctx, tx, `SELECT id FROM books WHERE user_id = ? AND source_id = ?`, userID, id)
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

// FileState はスキャン差分判定用の既存ファイル情報。
type FileState struct {
	ID             string
	Size           int64
	MTime          int64
	PageCountKnown bool
}

// FileStates はソース配下の既存書籍を rel_path → 状態 で返す。
func (st *Store) FileStates(ctx context.Context, sourceID int64) (map[string]FileState, error) {
	rows, err := st.db.QueryContext(ctx, `SELECT rel_path, id, size, mtime, page_count FROM books WHERE source_id = ?`, sourceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]FileState{}
	for rows.Next() {
		var p string
		var fs FileState
		var pc sql.NullInt64
		if err := rows.Scan(&p, &fs.ID, &fs.Size, &fs.MTime, &pc); err != nil {
			return nil, err
		}
		fs.PageCountKnown = pc.Valid
		out[p] = fs
	}
	return out, rows.Err()
}

// BookRecord はスキャンで得た書籍情報。
type BookRecord struct {
	ID        string
	UserID    int64
	SourceID  int64
	RelPath   string
	MIME      string
	Size      int64
	MTime     int64
	HasCover  bool
	PageCount int
	Pages     []meta.Page
	Meta      meta.Metadata
}

// UpsertBook は書籍を追加または更新する。
func (st *Store) UpsertBook(ctx context.Context, b *BookRecord) error {
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var seriesID sql.NullInt64
	if b.Meta.Series != "" {
		if err := tx.QueryRowContext(ctx, `INSERT INTO series (user_id, name) VALUES (?, ?)
			ON CONFLICT (user_id, name) DO UPDATE SET name = excluded.name RETURNING id`,
			b.UserID, b.Meta.Series).Scan(&seriesID); err != nil {
			return fmt.Errorf("series: %w", err)
		}
	}
	var seriesIndex sql.NullFloat64
	if b.Meta.SeriesIndex != nil {
		seriesIndex = sql.NullFloat64{Float64: *b.Meta.SeriesIndex, Valid: true}
	}
	now := time.Now().Unix()
	m := b.Meta
	if _, err := tx.ExecContext(ctx, `INSERT INTO books
		(id, user_id, source_id, rel_path, mime, size, mtime, title, sort_title, language, publisher, published,
		 description, series_id, series_index, has_cover, page_count, contributors, added_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET mime = excluded.mime, size = excluded.size, mtime = excluded.mtime,
		 title = excluded.title, sort_title = excluded.sort_title, language = excluded.language,
		 publisher = excluded.publisher, published = excluded.published, description = excluded.description,
		 series_id = excluded.series_id, series_index = excluded.series_index, has_cover = excluded.has_cover,
		 page_count = excluded.page_count, contributors = excluded.contributors, updated_at = excluded.updated_at
		 WHERE books.user_id = excluded.user_id`,
		b.ID, b.UserID, b.SourceID, b.RelPath, b.MIME, b.Size, b.MTime, m.Title, meta.SortKey(m.Title), m.Language,
		m.Publisher, m.Published, m.Description, seriesID, seriesIndex, b.HasCover, b.PageCount, contributorsText(m.Contributors), now, now); err != nil {
		return fmt.Errorf("book: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM book_pages WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for i, p := range b.Pages {
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_pages (book_id, page_num, entry_path, media_type) VALUES (?, ?, ?, ?)`,
			b.ID, i, p.EntryPath, p.MediaType); err != nil {
			return fmt.Errorf("page: %w", err)
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM book_authors WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for i, a := range m.Authors {
		var aid int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO authors (user_id, name, sort_name) VALUES (?, ?, ?)
			ON CONFLICT (user_id, name) DO UPDATE SET sort_name = excluded.sort_name RETURNING id`,
			b.UserID, a.Name, meta.SortKey(a.SortName)).Scan(&aid); err != nil {
			return fmt.Errorf("author: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO book_authors (book_id, author_id, position) VALUES (?, ?, ?)`, b.ID, aid, i); err != nil {
			return err
		}
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM book_tags WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for _, t := range m.Tags {
		var tid int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO tags (user_id, name) VALUES (?, ?)
			ON CONFLICT (user_id, name) DO UPDATE SET name = excluded.name RETURNING id`, b.UserID, t).Scan(&tid); err != nil {
			return fmt.Errorf("tag: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO book_tags (book_id, tag_id) VALUES (?, ?)`, b.ID, tid); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// DeleteBooks は書籍を削除する。
func (st *Store) DeleteBooks(ctx context.Context, userID int64, ids []string) error {
	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `DELETE FROM books WHERE user_id = ? AND id = ?`, userID, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// CleanupOrphans は書籍から参照されなくなった著者・シリーズ・タグを削除する。
func (st *Store) CleanupOrphans(ctx context.Context, userID int64) error {
	return cleanupOrphans(ctx, st.db, userID)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func cleanupOrphans(ctx context.Context, db execer, userID int64) error {
	for _, q := range []string{
		`DELETE FROM authors WHERE user_id = ? AND id NOT IN (SELECT author_id FROM book_authors)`,
		`DELETE FROM tags WHERE user_id = ? AND id NOT IN (SELECT tag_id FROM book_tags)`,
		`DELETE FROM series WHERE user_id = ? AND id NOT IN (SELECT series_id FROM books WHERE series_id IS NOT NULL)`,
	} {
		if _, err := db.ExecContext(ctx, q, userID); err != nil {
			return err
		}
	}
	return nil
}

// Ref は ID と名前の組。
type Ref struct {
	ID   int64
	Name string
}

// Book は配信用の書籍情報。
type Book struct {
	ID           string
	SourceID     int64
	RelPath      string
	MIME         string
	Size         int64
	MTime        time.Time
	Title        string
	Language     string
	Publisher    string
	Published    string
	Description  string
	Series       *Ref
	SeriesIndex  *float64
	HasCover     bool
	PageCount    int
	LastReadPage int
	LastReadAt   *time.Time
	AddedAt      time.Time
	UpdatedAt    time.Time
	Authors      []Ref
	Tags         []Ref
	PageMIMEs    map[string]int
}

// Order は書籍一覧の並び順。
type Order int

// Orders.
const (
	OrderTitle Order = iota
	OrderRecent
	OrderSeries
	OrderLastRead
)

// ReadStatus は読書状態による絞り込み条件。
type ReadStatus int

// Read statuses.
const (
	ReadStatusAll ReadStatus = iota
	ReadStatusUnread
	ReadStatusReading
)

// BookFilter は書籍一覧の絞り込み条件。0 / 空文字は条件なし。
type BookFilter struct {
	AuthorID   int64
	SeriesID   int64
	TagID      int64
	Query      string
	ReadStatus ReadStatus
}

const bookCols = `b.id, b.source_id, b.rel_path, b.mime, b.size, b.mtime, b.title, b.language, b.publisher,
	b.published, b.description, b.series_id, s.name, b.series_index, b.has_cover,
	COALESCE(b.page_count, 0), b.last_read_page, b.last_read_at, b.added_at, b.updated_at`

func scanBook(row interface{ Scan(...any) error }) (*Book, error) {
	var b Book
	var mtime, added, updated int64
	var seriesID sql.NullInt64
	var seriesName sql.NullString
	var seriesIndex sql.NullFloat64
	var lastReadAt sql.NullInt64
	if err := row.Scan(&b.ID, &b.SourceID, &b.RelPath, &b.MIME, &b.Size, &mtime, &b.Title, &b.Language, &b.Publisher,
		&b.Published, &b.Description, &seriesID, &seriesName, &seriesIndex, &b.HasCover,
		&b.PageCount, &b.LastReadPage, &lastReadAt, &added, &updated); err != nil {
		return nil, err
	}
	b.MTime, b.AddedAt, b.UpdatedAt = time.Unix(mtime, 0), time.Unix(added, 0), time.Unix(updated, 0)
	if lastReadAt.Valid {
		t := time.Unix(lastReadAt.Int64, 0)
		b.LastReadAt = &t
	}
	if seriesID.Valid {
		b.Series = &Ref{ID: seriesID.Int64, Name: seriesName.String}
	}
	if seriesIndex.Valid {
		v := seriesIndex.Float64
		b.SeriesIndex = &v
	}
	return &b, nil
}

// GetBookPage は書籍の指定ページ (0 始まり) の EPUB エントリ情報を返す。
func (st *Store) GetBookPage(ctx context.Context, userID int64, bookID string, pageNum int) (meta.Page, error) {
	var p meta.Page
	err := st.db.QueryRowContext(ctx, `SELECT bp.entry_path, bp.media_type
		FROM book_pages bp JOIN books b ON b.id = bp.book_id
		WHERE b.user_id = ? AND bp.book_id = ? AND bp.page_num = ?`, userID, bookID, pageNum).Scan(&p.EntryPath, &p.MediaType)
	if errors.Is(err, sql.ErrNoRows) {
		return meta.Page{}, ErrNotFound
	}
	return p, err
}

// UpdateLastRead は書籍の既読ページ (1 始まり) と日時を記録する。
func (st *Store) UpdateLastRead(ctx context.Context, userID int64, bookID string, page int) error {
	_, err := st.db.ExecContext(ctx, `UPDATE books SET last_read_page = ?, last_read_at = ?
		WHERE user_id = ? AND id = ?`, page, time.Now().Unix(), userID, bookID)
	return err
}

// GetBook はユーザーの書籍を 1 件返す。
func (st *Store) GetBook(ctx context.Context, userID int64, id string) (*Book, error) {
	b, err := scanBook(st.db.QueryRowContext(ctx, `SELECT `+bookCols+` FROM books b LEFT JOIN series s ON s.id = b.series_id
		WHERE b.user_id = ? AND b.id = ?`, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err := st.loadRefs(ctx, []*Book{b}); err != nil {
		return nil, err
	}
	return b, nil
}

// ListBooks は条件に合う書籍と総件数を返す。
func (st *Store) ListBooks(ctx context.Context, userID int64, f BookFilter, order Order, limit, offset int) ([]*Book, int, error) {
	where := []string{"b.user_id = ?"}
	args := []any{userID}
	if f.AuthorID != 0 {
		where = append(where, "b.id IN (SELECT book_id FROM book_authors WHERE author_id = ?)")
		args = append(args, f.AuthorID)
	}
	if f.SeriesID != 0 {
		where = append(where, "b.series_id = ?")
		args = append(args, f.SeriesID)
	}
	if f.TagID != 0 {
		where = append(where, "b.id IN (SELECT book_id FROM book_tags WHERE tag_id = ?)")
		args = append(args, f.TagID)
	}
	switch f.ReadStatus {
	case ReadStatusUnread:
		where = append(where, "b.last_read_page = 0")
	case ReadStatusReading:
		where = append(where, "b.last_read_page > 0 AND b.last_read_page < COALESCE(b.page_count, 0)")
	}
	// 各語はタイトル・シリーズ・著者名 (読み含む)・著者以外の作成者・タグ・出版社のいずれかに含まれればよい。
	// 「村上 春樹」と「村上春樹」のような表記揺れを吸収するため、保存値の空白を除いて照合する
	// (保存時に空白は半角 1 文字へ正規化済み、検索語は strings.Fields で空白を含まない)。
	for _, term := range strings.Fields(f.Query) {
		like := "%" + escapeLike(term) + "%"
		where = append(where, `(`+likeNoSpace("b.title")+` OR `+likeNoSpace("s.name")+` OR `+likeNoSpace("b.publisher")+` OR `+likeNoSpace("b.contributors")+` OR b.id IN (
			SELECT ba.book_id FROM book_authors ba JOIN authors a ON a.id = ba.author_id
			WHERE a.user_id = ? AND (`+likeNoSpace("a.name")+` OR `+likeNoSpace("a.sort_name")+`)) OR b.id IN (
			SELECT bt.book_id FROM book_tags bt JOIN tags t ON t.id = bt.tag_id
			WHERE t.user_id = ? AND `+likeNoSpace("t.name")+`))`)
		args = append(args, like, like, like, like, userID, like, like, userID, like)
	}
	from := ` FROM books b LEFT JOIN series s ON s.id = b.series_id WHERE ` + strings.Join(where, " AND ")

	var total int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	var orderBy string
	switch order {
	case OrderRecent:
		orderBy = "b.added_at DESC, b.sort_title"
	case OrderSeries:
		orderBy = "b.series_index IS NULL, b.series_index, b.sort_title"
	case OrderLastRead:
		orderBy = "b.last_read_at DESC, b.sort_title"
	default:
		orderBy = "b.sort_title, b.id"
	}
	// where / orderBy は固定文字列とプレースホルダのみから組み立てている。
	rows, err := st.db.QueryContext(ctx, `SELECT `+bookCols+from+` ORDER BY `+orderBy+` LIMIT ? OFFSET ?`, //nolint:gosec // 上記の通り
		append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var books []*Book
	for rows.Next() {
		b, err := scanBook(rows)
		if err != nil {
			return nil, 0, err
		}
		books = append(books, b)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := st.loadRefs(ctx, books); err != nil {
		return nil, 0, err
	}
	return books, total, nil
}

func (st *Store) loadRefs(ctx context.Context, books []*Book) error {
	if len(books) == 0 {
		return nil
	}
	byID := map[string]*Book{}
	ph := make([]string, len(books))
	args := make([]any, len(books))
	for i, b := range books {
		byID[b.ID] = b
		ph[i] = "?"
		args[i] = b.ID
	}
	in := strings.Join(ph, ",")
	// in はプレースホルダ (?) の列のみ。
	if err := st.queryRefs(ctx, `SELECT ba.book_id, a.id, a.name FROM book_authors ba JOIN authors a ON a.id = ba.author_id
		WHERE ba.book_id IN (`+in+`) ORDER BY ba.position`, args, func(bid string, r Ref) {
		byID[bid].Authors = append(byID[bid].Authors, r)
	}); err != nil {
		return err
	}
	if err := st.queryRefs(ctx, `SELECT bt.book_id, t.id, t.name FROM book_tags bt JOIN tags t ON t.id = bt.tag_id
		WHERE bt.book_id IN (`+in+`) ORDER BY t.name`, args, func(bid string, r Ref) {
		byID[bid].Tags = append(byID[bid].Tags, r)
	}); err != nil {
		return err
	}
	//nolint:gosec // in はプレースホルダ (?) の列のみ
	rows, err := st.db.QueryContext(ctx, `SELECT book_id, media_type, COUNT(*) FROM book_pages
		WHERE book_id IN (`+in+`) AND media_type != '' GROUP BY book_id, media_type`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bid, mime string
		var cnt int
		if err := rows.Scan(&bid, &mime, &cnt); err != nil {
			return err
		}
		b := byID[bid]
		if b.PageMIMEs == nil {
			b.PageMIMEs = map[string]int{}
		}
		b.PageMIMEs[mime] = cnt
	}
	return rows.Err()
}

func (st *Store) queryRefs(ctx context.Context, query string, args []any, fn func(bookID string, r Ref)) error {
	rows, err := st.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var bid string
		var r Ref
		if err := rows.Scan(&bid, &r.ID, &r.Name); err != nil {
			return err
		}
		fn(bid, r)
	}
	return rows.Err()
}

// Facet は分類 (著者・シリーズ・タグ) と所属書籍数、代表表紙情報。
type Facet struct {
	ID             int64
	Name           string
	Count          int
	CoverBookID    string
	CoverUpdatedAt time.Time
}

// FacetKind は分類の種類。
type FacetKind int

// Facet kinds.
const (
	FacetAuthor FacetKind = iota
	FacetSeries
	FacetTag
)

// ListFacets は分類の一覧と総件数を返す。
func (st *Store) ListFacets(ctx context.Context, userID int64, kind FacetKind, limit, offset int) ([]Facet, int, error) {
	var q string
	switch kind {
	case FacetAuthor:
		q = `SELECT a.id, a.name, COUNT(ba.book_id) FROM authors a JOIN book_authors ba ON ba.author_id = a.id
			WHERE a.user_id = ? GROUP BY a.id ORDER BY a.sort_name, a.name`
	case FacetSeries:
		q = `SELECT s.id, s.name, COUNT(b.id) FROM series s JOIN books b ON b.series_id = s.id
			WHERE s.user_id = ? GROUP BY s.id ORDER BY s.name`
	case FacetTag:
		q = `SELECT t.id, t.name, COUNT(bt.book_id) FROM tags t JOIN book_tags bt ON bt.tag_id = t.id
			WHERE t.user_id = ? GROUP BY t.id ORDER BY t.name`
	default:
		return nil, 0, fmt.Errorf("unknown facet kind %d", kind)
	}
	var total int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+q+`)`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := st.db.QueryContext(ctx, q+` LIMIT ? OFFSET ?`, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []Facet
	for rows.Next() {
		var f Facet
		if err := rows.Scan(&f.ID, &f.Name, &f.Count); err != nil {
			return nil, 0, err
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	if err := st.loadFacetCovers(ctx, userID, kind, out); err != nil {
		return nil, 0, err
	}
	return out, total, nil
}

func (st *Store) loadFacetCovers(ctx context.Context, userID int64, kind FacetKind, facets []Facet) error {
	if len(facets) == 0 {
		return nil
	}
	byID := make(map[int64]*Facet, len(facets))
	ph := make([]string, len(facets))
	args := make([]any, 0, len(facets)+1)
	args = append(args, userID)
	for i := range facets {
		byID[facets[i].ID] = &facets[i]
		ph[i] = "?"
		args = append(args, facets[i].ID)
	}
	in := strings.Join(ph, ",")
	// in はプレースホルダ (?) の列のみ。
	var q string
	switch kind {
	case FacetAuthor:
		q = `SELECT author_id, id, updated_at FROM (
			SELECT ba.author_id, b.id, b.updated_at,
				ROW_NUMBER() OVER (PARTITION BY ba.author_id ORDER BY b.sort_title, b.id) AS rn
			FROM book_authors ba JOIN books b ON b.id = ba.book_id
			WHERE b.user_id = ? AND b.has_cover = 1 AND ba.author_id IN (` + in + `)
		) WHERE rn = 1`
	case FacetSeries:
		q = `SELECT series_id, id, updated_at FROM (
			SELECT b.series_id, b.id, b.updated_at,
				ROW_NUMBER() OVER (PARTITION BY b.series_id ORDER BY b.series_index IS NULL, b.series_index, b.sort_title, b.id) AS rn
			FROM books b
			WHERE b.user_id = ? AND b.has_cover = 1 AND b.series_id IN (` + in + `)
		) WHERE rn = 1`
	case FacetTag:
		q = `SELECT tag_id, id, updated_at FROM (
			SELECT bt.tag_id, b.id, b.updated_at,
				ROW_NUMBER() OVER (PARTITION BY bt.tag_id ORDER BY b.sort_title, b.id) AS rn
			FROM book_tags bt JOIN books b ON b.id = bt.book_id
			WHERE b.user_id = ? AND b.has_cover = 1 AND bt.tag_id IN (` + in + `)
		) WHERE rn = 1`
	default:
		return fmt.Errorf("unknown facet kind %d", kind)
	}
	rows, err := st.db.QueryContext(ctx, q, args...) //nolint:gosec // in はプレースホルダ (?) の列のみ
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var fid int64
		var bid string
		var updated int64
		if err := rows.Scan(&fid, &bid, &updated); err != nil {
			return err
		}
		if f, ok := byID[fid]; ok {
			f.CoverBookID = bid
			f.CoverUpdatedAt = time.Unix(updated, 0)
		}
	}
	return rows.Err()
}

// FacetName はユーザーの分類名を返す。
func (st *Store) FacetName(ctx context.Context, userID int64, kind FacetKind, id int64) (string, error) {
	table := map[FacetKind]string{FacetAuthor: "authors", FacetSeries: "series", FacetTag: "tags"}[kind]
	if table == "" {
		return "", fmt.Errorf("unknown facet kind %d", kind)
	}
	var name string
	err := st.db.QueryRowContext(ctx, `SELECT name FROM `+table+` WHERE user_id = ? AND id = ?`, userID, id).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return name, err
}

// contributorsText は検索用に作成者の名前と読みを改行区切りで連結する。
// 改行は空白除去の対象外なので、別の名前をまたいで一致することはない。
func contributorsText(cs []meta.Author) string {
	var parts []string
	for _, c := range cs {
		parts = append(parts, c.Name)
		if c.SortName != "" && c.SortName != c.Name {
			parts = append(parts, c.SortName)
		}
	}
	return strings.Join(parts, "\n")
}

// likeNoSpace は列の空白を除いて LIKE で照合する SQL 断片を返す。col は固定の列名のみ渡すこと。
func likeNoSpace(col string) string {
	return `REPLACE(` + col + `, ' ', '') LIKE ? ESCAPE '\'`
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

func expectOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryStrings(ctx context.Context, q querier, query string, args ...any) ([]string, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}
