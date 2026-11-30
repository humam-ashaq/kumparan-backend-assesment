CREATE TABLE IF NOT EXISTS authors (
    id   TEXT PRIMARY KEY,
    name TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS articles (
    id         TEXT PRIMARY KEY,
    author_id  TEXT NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    body       TEXT NOT NULL,
    created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_articles_created_at_id
    ON articles (created_at DESC, id DESC);

CREATE INDEX IF NOT EXISTS idx_articles_author_id
    ON articles (author_id);

CREATE INDEX IF NOT EXISTS idx_authors_name_lower
    ON authors (LOWER(name));

CREATE INDEX IF NOT EXISTS idx_articles_fts_simple
    ON articles USING GIN (
        (
            setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
            setweight(to_tsvector('simple', COALESCE(body, '')), 'B')
        )
    );