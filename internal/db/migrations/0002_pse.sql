ALTER TABLE books ADD COLUMN page_count INTEGER;
ALTER TABLE books ADD COLUMN last_read_page INTEGER NOT NULL DEFAULT 0;
ALTER TABLE books ADD COLUMN last_read_at INTEGER;

CREATE TABLE book_pages (
    book_id    TEXT NOT NULL REFERENCES books(id) ON DELETE CASCADE,
    page_num   INTEGER NOT NULL,
    entry_path TEXT NOT NULL,
    media_type TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (book_id, page_num)
);
