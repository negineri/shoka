package library

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/meta"
)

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

// orderBy は並び順に対応する ORDER BY 句の中身を返す。
func (o Order) orderBy() string {
	switch o {
	case OrderRecent:
		return "b.added_at DESC, b.sort_title"
	case OrderSeries:
		return "b.series_index IS NULL, b.series_index, b.sort_title"
	case OrderLastRead:
		return "b.last_read_at DESC, b.sort_title"
	default:
		return "b.sort_title, b.id"
	}
}

const bookCols = `b.id, b.source_id, b.rel_path, b.mime, b.size, b.mtime, b.title, b.language, b.publisher,
	b.published, b.description, b.series_id, s.name, b.series_index, b.has_cover,
	COALESCE(b.page_count, 0), b.last_read_page, b.last_read_at, b.added_at, b.updated_at`

const bookFrom = ` FROM books b LEFT JOIN series s ON s.id = b.series_id`

func scanBook(row scanner) (*Book, error) {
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
	b.LastReadAt = timePtr(lastReadAt)
	if seriesID.Valid {
		b.Series = &Ref{ID: seriesID.Int64, Name: seriesName.String}
	}
	if seriesIndex.Valid {
		b.SeriesIndex = &seriesIndex.Float64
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
	b, err := scanBook(st.db.QueryRowContext(ctx, `SELECT `+bookCols+bookFrom+`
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
	where, args := f.where(userID)
	from := bookFrom + ` WHERE ` + where
	var total int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*)`+from, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	books, err := queryAll(ctx, st.db, scanBook,
		`SELECT `+bookCols+from+` ORDER BY `+order.orderBy()+` LIMIT ? OFFSET ?`, append(args, limit, offset)...)
	if err != nil {
		return nil, 0, err
	}
	if err := st.loadRefs(ctx, books); err != nil {
		return nil, 0, err
	}
	return books, total, nil
}

// where は絞り込み条件を WHERE 句の中身とその引数に変換する。
// 句は固定文字列とプレースホルダのみから組み立てる。
func (f BookFilter) where(userID int64) (string, []any) {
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
	return strings.Join(where, " AND "), args
}

// likeNoSpace は列の空白を除いて LIKE で照合する SQL 断片を返す。col は固定の列名のみ渡すこと。
func likeNoSpace(col string) string {
	return `REPLACE(` + col + `, ' ', '') LIKE ? ESCAPE '\'`
}

func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// loadRefs は books の著者・タグ・ページ画像形式の内訳をまとめて読み込む。
func (st *Store) loadRefs(ctx context.Context, books []*Book) error {
	if len(books) == 0 {
		return nil
	}
	byID := make(map[string]*Book, len(books))
	args := make([]any, len(books))
	for i, b := range books {
		byID[b.ID] = b
		args[i] = b.ID
	}
	in := placeholders(len(books))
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
	return forEachRow(ctx, st.db, func(row scanner) error {
		var bid, mime string
		var count int
		if err := row.Scan(&bid, &mime, &count); err != nil {
			return err
		}
		b := byID[bid]
		if b.PageMIMEs == nil {
			b.PageMIMEs = map[string]int{}
		}
		b.PageMIMEs[mime] = count
		return nil
	}, `SELECT book_id, media_type, COUNT(*) FROM book_pages
		WHERE book_id IN (`+in+`) AND media_type != '' GROUP BY book_id, media_type`, args...)
}

func (st *Store) queryRefs(ctx context.Context, query string, args []any, fn func(bookID string, r Ref)) error {
	return forEachRow(ctx, st.db, func(row scanner) error {
		var bid string
		var r Ref
		if err := row.Scan(&bid, &r.ID, &r.Name); err != nil {
			return err
		}
		fn(bid, r)
		return nil
	}, query, args...)
}
