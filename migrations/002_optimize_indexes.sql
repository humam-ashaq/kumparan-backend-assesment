-- +migrate Up

-- 1. Hapus index lama yang sudah dicakup oleh index baru
DROP INDEX IF EXISTS idx_articles_author_id;
DROP INDEX IF EXISTS idx_articles_fts_simple;

-- 2. Composite index untuk filter author + keyset pagination tanpa sort ulang 300.000 baris
CREATE INDEX IF NOT EXISTS idx_articles_author_created_id
    ON articles (author_id, created_at DESC, id DESC);

-- 3. Kolom STORED tsvector bilingual (Indonesia/simple + English) dengan bobot A (title) & B (body)
ALTER TABLE articles
    ADD COLUMN IF NOT EXISTS search_vector TSVECTOR
    GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('english', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(body, '')), 'B') ||
        setweight(to_tsvector('english', COALESCE(body, '')), 'B')
    ) STORED;

-- 4. GIN index pada kolom fisik search_vector
CREATE INDEX IF NOT EXISTS idx_articles_search_vector_gin
    ON articles USING GIN (search_vector);

-- 5. Perbarui statistik planner setelah penambahan kolom & index baru
ANALYZE authors;
ANALYZE articles;