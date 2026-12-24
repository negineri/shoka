// Package library はユーザー毎の書庫 (ソースと書籍) の永続化とスキャンを扱う。
// Store の書籍・ソース操作はすべて userID を必須引数に取り、他ユーザーのデータに触れないようにしている。
package library

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ErrNotFound は対象が存在しない (または他ユーザーのもの)。
var ErrNotFound = errors.New("not found")

// Store は SQLite 上の書庫データ。
type Store struct{ db *sql.DB }

// NewStore creates a Store.
func NewStore(db *sql.DB) *Store { return &Store{db: db} }

// scanner は *sql.Row と *sql.Rows に共通する読み取り操作。
type scanner interface{ Scan(dest ...any) error }

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// forEachRow は問い合わせ結果の各行について fn を呼ぶ。
func forEachRow(ctx context.Context, q querier, fn func(scanner) error, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err()
}

// queryAll は問い合わせ結果の全行を scan で読み取って返す。
func queryAll[T any](ctx context.Context, q querier, scan func(scanner) (T, error), query string, args ...any) ([]T, error) {
	var out []T
	err := forEachRow(ctx, q, func(row scanner) error {
		v, err := scan(row)
		if err != nil {
			return err
		}
		out = append(out, v)
		return nil
	}, query, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func scanString(row scanner) (string, error) {
	var s string
	err := row.Scan(&s)
	return s, err
}

// expectOne は更新対象が 1 件もなければ ErrNotFound を返す。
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

// placeholders は IN 句に使う n 個のプレースホルダ (?,?,...) を返す。
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// timePtr は NULL 可の UNIX 時刻を変換する。
func timePtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0)
	return &t
}
