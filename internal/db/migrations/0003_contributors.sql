-- 著者 (role=aut) 以外の作成者名 (イラスト・翻訳など)。検索専用で、名前と読みを改行区切りで保持する。
ALTER TABLE books ADD COLUMN contributors TEXT NOT NULL DEFAULT '';

-- 既存の EPUB を次回スキャンで再解析させ、contributors を埋める。
UPDATE books SET mtime = 0 WHERE mime = 'application/epub+zip';
