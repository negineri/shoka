package library

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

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

// facetSchema は分類の種類ごとのテーブル構成。値はすべて固定文字列で、SQL の組み立てにそのまま使う。
type facetSchema struct {
	table      string // 分類のテーブル (別名 f)
	order      string // 一覧の並び順
	members    string // 分類と書籍を対応付けるテーブル (別名 m)
	facetCol   string // members の分類 ID 列
	bookCol    string // members の書籍 ID 列
	coverOrder string // 代表表紙に使う書籍 (別名 b) の優先順
}

var facetSchemas = map[FacetKind]facetSchema{
	FacetAuthor: {table: "authors", order: "f.sort_name, f.name",
		members: "book_authors", facetCol: "author_id", bookCol: "book_id", coverOrder: "b.sort_title, b.id"},
	FacetSeries: {table: "series", order: "f.name",
		members: "books", facetCol: "series_id", bookCol: "id",
		coverOrder: "b.series_index IS NULL, b.series_index, b.sort_title, b.id"},
	FacetTag: {table: "tags", order: "f.name",
		members: "book_tags", facetCol: "tag_id", bookCol: "book_id", coverOrder: "b.sort_title, b.id"},
}

func (k FacetKind) schema() (facetSchema, error) {
	fs, ok := facetSchemas[k]
	if !ok {
		return facetSchema{}, fmt.Errorf("unknown facet kind %d", k)
	}
	return fs, nil
}

// ListFacets は分類の一覧と総件数を返す。
func (st *Store) ListFacets(ctx context.Context, userID int64, kind FacetKind, limit, offset int) ([]Facet, int, error) {
	fs, err := kind.schema()
	if err != nil {
		return nil, 0, err
	}
	q := `SELECT f.id, f.name, COUNT(*) FROM ` + fs.table + ` f JOIN ` + fs.members + ` m ON m.` + fs.facetCol + ` = f.id
		WHERE f.user_id = ? GROUP BY f.id ORDER BY ` + fs.order
	var total int
	if err := st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM (`+q+`)`, userID).Scan(&total); err != nil {
		return nil, 0, err
	}
	facets, err := queryAll(ctx, st.db, func(row scanner) (Facet, error) {
		var f Facet
		err := row.Scan(&f.ID, &f.Name, &f.Count)
		return f, err
	}, q+` LIMIT ? OFFSET ?`, userID, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	if err := st.loadFacetCovers(ctx, userID, fs, facets); err != nil {
		return nil, 0, err
	}
	return facets, total, nil
}

// loadFacetCovers は各分類の代表表紙 (表紙のある書籍のうち coverOrder の先頭) を設定する。
func (st *Store) loadFacetCovers(ctx context.Context, userID int64, fs facetSchema, facets []Facet) error {
	if len(facets) == 0 {
		return nil
	}
	byID := make(map[int64]*Facet, len(facets))
	args := []any{userID}
	for i := range facets {
		byID[facets[i].ID] = &facets[i]
		args = append(args, facets[i].ID)
	}
	return forEachRow(ctx, st.db, func(row scanner) error {
		var facetID, updated int64
		var bookID string
		if err := row.Scan(&facetID, &bookID, &updated); err != nil {
			return err
		}
		if f, ok := byID[facetID]; ok {
			f.CoverBookID, f.CoverUpdatedAt = bookID, time.Unix(updated, 0)
		}
		return nil
	}, `SELECT facet_id, id, updated_at FROM (
			SELECT m.`+fs.facetCol+` AS facet_id, b.id, b.updated_at,
				ROW_NUMBER() OVER (PARTITION BY m.`+fs.facetCol+` ORDER BY `+fs.coverOrder+`) AS rn
			FROM `+fs.members+` m JOIN books b ON b.id = m.`+fs.bookCol+`
			WHERE b.user_id = ? AND b.has_cover = 1 AND m.`+fs.facetCol+` IN (`+placeholders(len(facets))+`)
		) WHERE rn = 1`, args...)
}

// FacetName はユーザーの分類名を返す。
func (st *Store) FacetName(ctx context.Context, userID int64, kind FacetKind, id int64) (string, error) {
	fs, err := kind.schema()
	if err != nil {
		return "", err
	}
	name, err := scanString(st.db.QueryRowContext(ctx, `SELECT name FROM `+fs.table+` WHERE user_id = ? AND id = ?`, userID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return name, err
}

// CleanupOrphans は書籍から参照されなくなった著者・シリーズ・タグを削除する。
func (st *Store) CleanupOrphans(ctx context.Context, userID int64) error {
	return cleanupOrphans(ctx, st.db, userID)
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
