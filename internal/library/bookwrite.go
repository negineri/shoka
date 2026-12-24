package library

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/negineri/shoka/internal/meta"
)

// FileState はスキャン差分判定用の既存ファイル情報。
type FileState struct {
	ID             string
	Size           int64
	MTime          int64
	PageCountKnown bool
}

// FileStates はソース配下の既存書籍を rel_path → 状態 で返す。
func (st *Store) FileStates(ctx context.Context, sourceID int64) (map[string]FileState, error) {
	out := map[string]FileState{}
	err := forEachRow(ctx, st.db, func(row scanner) error {
		var p string
		var fs FileState
		if err := row.Scan(&p, &fs.ID, &fs.Size, &fs.MTime, &fs.PageCountKnown); err != nil {
			return err
		}
		out[p] = fs
		return nil
	}, `SELECT rel_path, id, size, mtime, page_count IS NOT NULL FROM books WHERE source_id = ?`, sourceID)
	if err != nil {
		return nil, err
	}
	return out, nil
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

	m := b.Meta
	var seriesID sql.NullInt64
	if m.Series != "" {
		if err := tx.QueryRowContext(ctx, `INSERT INTO series (user_id, name) VALUES (?, ?)
			ON CONFLICT (user_id, name) DO UPDATE SET name = excluded.name RETURNING id`,
			b.UserID, m.Series).Scan(&seriesID); err != nil {
			return fmt.Errorf("series: %w", err)
		}
	}
	now := time.Now().Unix()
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
		m.Publisher, m.Published, m.Description, seriesID, m.SeriesIndex, b.HasCover, b.PageCount, contributorsText(m.Contributors), now, now); err != nil {
		return fmt.Errorf("book: %w", err)
	}
	for _, replace := range []func(context.Context, *sql.Tx, *BookRecord) error{replacePages, replaceAuthors, replaceTags} {
		if err := replace(ctx, tx, b); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// replacePages は書籍のページ一覧を入れ替える。
func replacePages(ctx context.Context, tx *sql.Tx, b *BookRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_pages WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for i, p := range b.Pages {
		if _, err := tx.ExecContext(ctx, `INSERT INTO book_pages (book_id, page_num, entry_path, media_type) VALUES (?, ?, ?, ?)`,
			b.ID, i, p.EntryPath, p.MediaType); err != nil {
			return fmt.Errorf("page: %w", err)
		}
	}
	return nil
}

// replaceAuthors は書籍の著者を入れ替える。
func replaceAuthors(ctx context.Context, tx *sql.Tx, b *BookRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_authors WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for i, a := range b.Meta.Authors {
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
	return nil
}

// replaceTags は書籍のタグを入れ替える。
func replaceTags(ctx context.Context, tx *sql.Tx, b *BookRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM book_tags WHERE book_id = ?`, b.ID); err != nil {
		return err
	}
	for _, t := range b.Meta.Tags {
		var tid int64
		if err := tx.QueryRowContext(ctx, `INSERT INTO tags (user_id, name) VALUES (?, ?)
			ON CONFLICT (user_id, name) DO UPDATE SET name = excluded.name RETURNING id`, b.UserID, t).Scan(&tid); err != nil {
			return fmt.Errorf("tag: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO book_tags (book_id, tag_id) VALUES (?, ?)`, b.ID, tid); err != nil {
			return err
		}
	}
	return nil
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
