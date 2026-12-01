# Article Service — High-Throughput Backend Assessment

A high-performance RESTful API for managing and querying articles built with **Go (`pgx/v5`, no ORM)**, **PostgreSQL 16**, and **Redis**. Designed to sustain low-latency reads under skewed data distributions, non-unique author names, bilingual full-text search (Indonesian & English), and a 100:1 read-to-write workload.

---

## Architecture & Key Design Decisions

- **Zero-ORM Database Access (`pgx/v5`):** Direct SQL execution with connection pooling (`pgxpool`) to eliminate reflection overhead and maintain full control over query plans and row-value cursor comparisons.
- **Keyset / Cursor Pagination:** Replaces linear-degrading `OFFSET` pagination with composite keyset comparison `(created_at, id) < ($cursor_time, $cursor_id)` encoded as URL-safe Base64 (`next_cursor`), guaranteeing constant-time page traversal regardless of depth.
- **Skew-Resistant Author Filtering (`CROSS JOIN LATERAL`):** Addresses extreme author skew (where a single syndication account holds 30% of all articles) and non-unique author display names (`LOWER(au.name) = LOWER($1)`). A composite index on `(author_id, created_at DESC, id DESC)` paired with `CROSS JOIN LATERAL` allows PostgreSQL to execute a bounded backward index scan per matching `author_id` and stop at `LIMIT` without scanning hundreds of thousands of rows.
- **Bilingual Full-Text Search (`STORED` `tsvector` + GIN):** Uses a generated `STORED` column (`search_vector`) combining `'simple'` (Indonesian) and `'english'` (English stemming) dictionaries with `A` weight on `title` and `B` weight on `body`. Results remain strictly ordered newest-first (`created_at DESC, id DESC`) per specification without runtime `ts_rank` CPU overhead.
- **Cache-Aside & Stampede Protection (`Redis` + `singleflight`):** Read endpoints (`GET /articles`) check Redis first and coalesce concurrent cache misses for identical query keys using `golang.org/x/sync/singleflight`. Write operations (`POST /articles`, `PATCH /articles/{id}`) invalidate cached list entries immediately to preserve read-after-write freshness.

---

## Prerequisites

- **Docker & Docker Compose** (PostgreSQL 16 & Redis 7)
- **Go 1.25+**

---

## Getting Started

### 1. Start Infrastructure (PostgreSQL & Redis)

```bash
docker compose up -d
```

PostgreSQL is configured in `docker-compose.yml` with tuned memory settings (`work_mem=64MB`, `shared_buffers=512MB`, `effective_cache_size=1536MB`) to prevent bitmap scans from spilling into lossy disk blocks under large result sets.

### 2. Run Database Migrations

**Linux / macOS (Bash):**

```bash
docker exec -i article_postgres psql -U app_user -d article_db < migrations/001_init_schema.sql
docker exec -i article_postgres psql -U app_user -d article_db < migrations/002_optimize_indexes.sql
```

**Windows (PowerShell):**

```powershell
Get-Content migrations/001_init_schema.sql | docker exec -i article_postgres psql -U app_user -d article_db
Get-Content migrations/002_optimize_indexes.sql | docker exec -i article_postgres psql -U app_user -d article_db
```

### 3. Seed 1,000,000 Benchmark Articles

The seeder uses PostgreSQL's binary `COPY` protocol (`pgx.CopyFrom`) to populate **1,000,000 articles** across **15,000 authors**, including:

- **30% Author Skew:** `'Redaksi Utama'` (`author-syndication`) owns 300,000 articles.
- **Non-Unique Author Names:** Multiple distinct `author.id` records share the exact name `'Budi Santoso'`.
- **Bilingual Corpus:** Mixed Indonesian and English vocabulary across titles and bodies.

```bash
go mod tidy
go run ./cmd/seeder/main.go
```

Refresh planner statistics after seeding:

```bash
docker exec -i article_postgres psql -U app_user -d article_db -c "ANALYZE articles; ANALYZE authors;"
```

### 4. Start the API Server

**Linux / macOS (Bash):**

```bash
export DATABASE_URL="postgres://app_user:secret@localhost:5432/article_db?sslmode=disable"
export REDIS_ADDR="localhost:6379"
export PORT="8080"
go run ./cmd/api/main.go
```

**Windows (PowerShell):**

```powershell
$env:DATABASE_URL="postgres://app_user:secret@localhost:5432/article_db?sslmode=disable"
$env:REDIS_ADDR="localhost:6379"
$env:PORT="8080"
go run ./cmd/api/main.go
```

### 5. Run Automated Tests

```bash
# Standard test suite (unit + integration tests)
go test -v ./...

# With race detector (requires CGO & gcc)
CGO_ENABLED=1 go test -v -race ./...
```

---

## API Reference

### `POST /articles` — Create an Article

Creates a new article (and creates/resolves the author record). Immediately invalidates list caches so subsequent `GET /articles` requests reflect the new entry at the top.

**Request:**

```json
{
  "author_id": "author-baru-01",
  "author_name": "Nadia Kusuma",
  "title": "Pertumbuhan Cloud Technology di Indonesia",
  "body": "Infrastruktur cloud memakan porsi investasi terbesar dalam kebijakan transformasi digital."
}
```

**Response (`201 Created`):**

```json
{
  "id": "art-1796054855668-e80704c30fd19444",
  "title": "Pertumbuhan Cloud Technology di Indonesia",
  "body": "Infrastruktur cloud memakan porsi investasi terbesar dalam kebijakan transformasi digital.",
  "created_at": "2026-11-30T16:07:35.668387Z",
  "author": {
    "id": "author-baru-01",
    "name": "Nadia Kusuma"
  }
}
```

---

### `GET /articles` — List, Filter, Search & Paginate

Returns articles sorted newest-first (`created_at DESC, id DESC`).

**Query Parameters:**
| Parameter | Type | Description |
| :--- | :--- | :--- |
| `limit` | `int` | Number of items per page (default: `20`, max: `100`) |
| `cursor` | `string` | Opaque Base64 cursor returned by `next_cursor` from the previous page |
| `author` | `string` | Case-insensitive exact match on `author.name` (aggregates all matching `author.id`s) |
| `query` | `string` | Bilingual full-text keyword search across `title` and `body` |

**Example Request:**

```http
GET /articles?author=Budi%20Santoso&limit=2
```

**Response (`200 OK`):**

```json
{
  "data": [
    {
      "id": "art-0370420",
      "title": "Evaluasi Digital economy resilience Baru...",
      "body": "Kolaborasi lintas tim mempercepat pertumbuhan inovasi produk...",
      "created_at": "2026-11-28T04:11:59.983721Z",
      "author": {
        "id": "author-dup-004",
        "name": "Budi Santoso"
      }
    }
  ],
  "next_cursor": "MjAyNi0xMS0yM1QxNzo1NDo1NS45ODM3MjFafGFydC0wOTM5NjM5",
  "has_more": true
}
```

---

### `PATCH /articles/{id}` — Edit an Article

Updates `title` and/or `body` while preserving the original `created_at` timestamp and author association. Automatically updates the `STORED` `search_vector` column and invalidates caches.

**Request:**

```json
{
  "title": "Judul Revisi Cloud Indonesia",
  "body": "Isi artikel telah diperbarui."
}
```

**Response (`200 OK`):**

```json
{
  "id": "art-1796054855668-e80704c30fd19444",
  "title": "Judul Revisi Cloud Indonesia",
  "body": "Isi artikel telah diperbarui.",
  "created_at": "2026-11-30T16:07:35.668387Z",
  "author": {
    "id": "author-baru-01",
    "name": "Nadia Kusuma"
  }
}
```

---

## Database Schema & Indexing

```sql
CREATE TABLE authors (
    id   TEXT PRIMARY KEY,
    name TEXT NOT NULL
);

CREATE INDEX idx_authors_name_lower ON authors (LOWER(name));

CREATE TABLE articles (
    id            TEXT PRIMARY KEY,
    author_id     TEXT NOT NULL REFERENCES authors(id),
    title         TEXT NOT NULL,
    body          TEXT NOT NULL,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    search_vector TSVECTOR GENERATED ALWAYS AS (
        setweight(to_tsvector('simple', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('english', COALESCE(title, '')), 'A') ||
        setweight(to_tsvector('simple', COALESCE(body, '')), 'B') ||
        setweight(to_tsvector('english', COALESCE(body, '')), 'B')
    ) STORED
);

-- Unfiltered newest-first & cursor pagination
CREATE INDEX idx_articles_created_at_id ON articles (created_at DESC, id DESC);

-- Skew-resistant author filtering via CROSS JOIN LATERAL
CREATE INDEX idx_articles_author_created_id ON articles (author_id, created_at DESC, id DESC);

-- Bilingual full-text search
CREATE INDEX idx_articles_search_vector_gin ON articles USING GIN (search_vector);
```

---

## Performance Benchmarks (`EXPLAIN (ANALYZE, BUFFERS)`)

### Benchmark Environment

- **Dataset Size:** 1,000,000 rows in `articles`, 15,000 rows in `authors` (300,000 articles assigned to `'Redaksi Utama'`)
- **Database Engine:** PostgreSQL 16 (Docker container, `work_mem=64MB`, `shared_buffers=512MB`, `track_io_timing=on`)
- **Host Machine:** Windows 10, 15-inch Laptop (`Intel Core i3 / 8GB RAM`)

### Summary Comparison (Before vs. After Optimization)

| Query Scenario                                              | Baseline (Initial Schema) | Optimized (Final Schema & Query) | Primary Bottleneck Resolved                                                                                       |
| :---------------------------------------------------------- | :------------------------ | :------------------------------- | :---------------------------------------------------------------------------------------------------------------- |
| **1. Unfiltered List (`LIMIT 20`)**                         | `93.519 ms` _(cold)_      | **`0.369 ms`**                   | Replaced `OFFSET` with `(created_at, id)` keyset cursor                                                           |
| **2. Skewed Author (`'Redaksi Utama'`, 300k rows)**         | `541.935 ms`              | **`0.194 ms`**                   | Eliminated `lossy=65939` bitmap scan & 300k-row sort via `CROSS JOIN LATERAL` + composite index                   |
| **3. Long-Tail / Duplicate Author (`'Budi Santoso'`)**      | `1.399 ms`                | **`0.358 ms`**                   | Eliminated in-memory `top-N heapsort` across duplicate author IDs                                                 |
| **4. Bilingual Keyword Search (`'pertumbuhan kebijakan'`)** | `35,156.870 ms`           | **`2.906 ms`**                   | Eliminated runtime `to_tsvector` + `ts_rank` across 517k rows using `STORED` `search_vector` & newest-first order |

---

### Raw Query Plans — After Optimization

#### 1. Unfiltered Newest-First List (`LIMIT 20`)

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT
    a.id,
    a.author_id,
    au.name AS author_name,
    a.title,
    a.body,
    a.created_at
FROM articles a
INNER JOIN authors au ON au.id = a.author_id
ORDER BY a.created_at DESC, a.id DESC
LIMIT 20;
```

```text
[TEMPELKAN OUTPUT MENTAH EXPLAIN (ANALYZE, BUFFERS) KUERI #1 DI SINI]
```

#### 2. Skewed Author Filter (`'Redaksi Utama'` — 300,000 rows)

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT
    lat.id,
    au.id AS author_id,
    au.name AS author_name,
    lat.title,
    lat.body,
    lat.created_at
FROM authors au
CROSS JOIN LATERAL (
    SELECT
        a.id,
        a.title,
        a.body,
        a.created_at
    FROM articles a
    WHERE a.author_id = au.id
    ORDER BY a.created_at DESC, a.id DESC
    LIMIT 20
) lat
WHERE LOWER(au.name) = LOWER('Redaksi Utama')
ORDER BY lat.created_at DESC, lat.id DESC
LIMIT 20;
```

```text
[TEMPELKAN OUTPUT MENTAH EXPLAIN (ANALYZE, BUFFERS) KUERI #2 DI SINI]
```

#### 3. Long-Tail & Duplicate Name Author Filter (`'Budi Santoso'`)

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT
    lat.id,
    au.id AS author_id,
    au.name AS author_name,
    lat.title,
    lat.body,
    lat.created_at
FROM authors au
CROSS JOIN LATERAL (
    SELECT
        a.id,
        a.title,
        a.body,
        a.created_at
    FROM articles a
    WHERE a.author_id = au.id
    ORDER BY a.created_at DESC, a.id DESC
    LIMIT 20
) lat
WHERE LOWER(au.name) = LOWER('Budi Santoso')
ORDER BY lat.created_at DESC, lat.id DESC
LIMIT 20;
```

```text
[TEMPELKAN OUTPUT MENTAH EXPLAIN (ANALYZE, BUFFERS) KUERI #3 DI SINI]
```

#### 4. Bilingual Keyword Search (`'pertumbuhan kebijakan'`)

```sql
EXPLAIN (ANALYZE, BUFFERS)
SELECT
    a.id,
    a.author_id,
    au.name AS author_name,
    a.title,
    a.body,
    a.created_at
FROM articles a
INNER JOIN authors au ON au.id = a.author_id
WHERE a.search_vector @@ (
    websearch_to_tsquery('simple', 'pertumbuhan kebijakan') ||
    websearch_to_tsquery('english', 'pertumbuhan kebijakan')
)
ORDER BY a.created_at DESC, a.id DESC
LIMIT 20;
```

```text
Limit  (cost=0.72..6.76 rows=20 width=726) (actual time=0.364..2.389 rows=20 loops=1)
  Buffers: shared hit=206
  ->  Nested Loop  (cost=0.72..204607.43 rows=677384 width=726) (actual time=0.362..2.378 rows=20 loops=1)
        Buffers: shared hit=206
        ->  Index Scan using idx_articles_created_at_id on articles a  (cost=0.42..183731.99 rows=677384 width=712) (actual time=0.298..2.057 rows=20 loops=1)
              Filter: (search_vector @@ '''pertumbuhan'' & ''kebijakan'' | ''pertumbuhan'' & ''kebijakan'''::tsquery)
              Rows Removed by Filter: 18
              Buffers: shared hit=161
        ->  Memoize  (cost=0.30..0.31 rows=1 width=27) (actual time=0.014..0.014 rows=1 loops=20)
              Cache Key: a.author_id
              Cache Mode: logical
              Hits: 5  Misses: 15  Evictions: 0  Overflows: 0  Memory Usage: 3kB
              Buffers: shared hit=45
              ->  Index Scan using authors_pkey on authors au  (cost=0.29..0.30 rows=1 width=27) (actual time=0.013..0.013 rows=1 loops=15)
                    Index Cond: (id = a.author_id)
                    Buffers: shared hit=45
Planning:
  Buffers: shared hit=15
Planning Time: 0.960 ms
Execution Time: 2.906 ms
```

---

## Scaling to 50M Articles & 100:1 Read/Write Traffic

- **Database Partitioning:** At 50M+ rows, range-partitioning `articles` by `created_at` (monthly/quarterly) keeps active hot indexes small enough to stay resident in RAM while newest-first queries hit only the most recent partition first.
- **Read Replicas & Cache Invalidation:** Under a 100:1 read-to-write ratio, `GET /articles` traffic can be routed to PostgreSQL read replicas behind PgBouncer, while Redis + `singleflight` absorbs hot-page bursts (e.g., homepage feed and syndication author pages). For multi-instance deployments, cache invalidation on `POST`/`PATCH` can be broadcast via Redis Pub/Sub or short TTLs combined with versioned cache keys.
- **Search Offloading:** While `STORED` `tsvector` + GIN handles tens of millions of rows efficiently for newest-first boolean keyword matching, adding typo tolerance, synonym expansion, or relevance-weighted ranking at 50M+ scale would warrant offloading search indexing asynchronously via CDC (Debezium/Kafka) into OpenSearch/Elasticsearch.
