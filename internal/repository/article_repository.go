package repository

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"backend-assesment/internal/domain"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type ArticleRepository struct {
	pool *pgxpool.Pool
}

func NewArticleRepository(pool *pgxpool.Pool) *ArticleRepository {
	return &ArticleRepository{pool: pool}
}

func generateArticleID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return fmt.Sprintf("art-%d-%s", time.Now().UTC().UnixMilli(), hex.EncodeToString(b[:])), nil
}

func (r *ArticleRepository) Create(ctx context.Context, req domain.CreateArticleRequest) (domain.Article, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return domain.Article{}, fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var authorName string
	if req.AuthorName != "" {
		// Buat author baru jika belum ada; jika ID sudah ada, pertahankan data yang tersimpan
		_, err = tx.Exec(ctx, `
			INSERT INTO authors (id, name)
			VALUES ($1, $2)
			ON CONFLICT (id) DO NOTHING
		`, req.AuthorID, req.AuthorName)
		if err != nil {
			return domain.Article{}, fmt.Errorf("insert author: %w", err)
		}
	}

	err = tx.QueryRow(ctx, `SELECT name FROM authors WHERE id = $1`, req.AuthorID).Scan(&authorName)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Article{}, fmt.Errorf("%w: author_id %q does not exist", domain.ErrAuthorNotFound, req.AuthorID)
		}
		return domain.Article{}, fmt.Errorf("select author: %w", err)
	}

	articleID := req.ID
	if articleID == "" {
		articleID, err = generateArticleID()
		if err != nil {
			return domain.Article{}, fmt.Errorf("generate article id: %w", err)
		}
	}

	nowUTC := time.Now().UTC().Truncate(time.Microsecond)
	var created domain.Article
	created.Author = domain.Author{
		ID:   req.AuthorID,
		Name: authorName,
	}

	err = tx.QueryRow(ctx, `
		INSERT INTO articles (id, author_id, title, body, created_at)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING id, title, body, created_at
	`, articleID, req.AuthorID, req.Title, req.Body, nowUTC).Scan(
		&created.ID,
		&created.Title,
		&created.Body,
		&created.CreatedAt,
	)
	if err != nil {
		return domain.Article{}, fmt.Errorf("insert article: %w", err)
	}
	created.CreatedAt = created.CreatedAt.UTC()

	if err := tx.Commit(ctx); err != nil {
		return domain.Article{}, fmt.Errorf("commit tx: %w", err)
	}

	return created, nil
}

func (r *ArticleRepository) Update(ctx context.Context, id string, req domain.UpdateArticleRequest) (domain.Article, error) {
	// Kolom created_at tidak diubah; kolom search_vector (STORED) diperbarui otomatis oleh PostgreSQL
	var updated domain.Article
	err := r.pool.QueryRow(ctx, `
		WITH updated_article AS (
			UPDATE articles
			SET
				title = COALESCE($2, title),
				body  = COALESCE($3, body)
			WHERE id = $1
			RETURNING id, author_id, title, body, created_at
		)
		SELECT
			ua.id,
			ua.title,
			ua.body,
			ua.created_at,
			au.id,
			au.name
		FROM updated_article ua
		INNER JOIN authors au ON au.id = ua.author_id
	`, id, req.Title, req.Body).Scan(
		&updated.ID,
		&updated.Title,
		&updated.Body,
		&updated.CreatedAt,
		&updated.Author.ID,
		&updated.Author.Name,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.Article{}, fmt.Errorf("%w: article %q", domain.ErrNotFound, id)
		}
		return domain.Article{}, fmt.Errorf("update article: %w", err)
	}

	updated.CreatedAt = updated.CreatedAt.UTC()
	return updated, nil
}

func (r *ArticleRepository) List(ctx context.Context, params domain.ListArticlesParams, cursor domain.Cursor) ([]domain.Article, bool, error) {
	fetchLimit := params.Limit + 1 // ambil 1 baris ekstra untuk deteksi has_more
	hasCursor := !cursor.CreatedAt.IsZero() && cursor.ID != ""
	hasAuthor := params.Author != ""
	hasQuery := params.Query != ""

	var (
		rows pgx.Rows
		err  error
	)

	switch {
	// Kasus 1: Filter author (memakai CROSS JOIN LATERAL agar early-stop pada author 300k artikel)
	case hasAuthor && !hasQuery:
		if !hasCursor {
			rows, err = r.pool.Query(ctx, `
				SELECT
					lat.id,
					lat.title,
					lat.body,
					lat.created_at,
					au.id,
					au.name
				FROM authors au
				CROSS JOIN LATERAL (
					SELECT a.id, a.title, a.body, a.created_at
					FROM articles a
					WHERE a.author_id = au.id
					ORDER BY a.created_at DESC, a.id DESC
					LIMIT $2
				) lat
				WHERE LOWER(au.name) = LOWER($1)
				ORDER BY lat.created_at DESC, lat.id DESC
				LIMIT $2
			`, params.Author, fetchLimit)
		} else {
			rows, err = r.pool.Query(ctx, `
				SELECT
					lat.id,
					lat.title,
					lat.body,
					lat.created_at,
					au.id,
					au.name
				FROM authors au
				CROSS JOIN LATERAL (
					SELECT a.id, a.title, a.body, a.created_at
					FROM articles a
					WHERE a.author_id = au.id
					  AND (a.created_at, a.id) < ($2, $3)
					ORDER BY a.created_at DESC, a.id DESC
					LIMIT $4
				) lat
				WHERE LOWER(au.name) = LOWER($1)
				ORDER BY lat.created_at DESC, lat.id DESC
				LIMIT $4
			`, params.Author, cursor.CreatedAt, cursor.ID, fetchLimit)
		}

	// Kasus 2: Pencarian kata kunci bilingual pada kolom STORED search_vector
	case hasQuery && !hasAuthor:
		if !hasCursor {
			rows, err = r.pool.Query(ctx, `
				SELECT
					a.id,
					a.title,
					a.body,
					a.created_at,
					au.id,
					au.name
				FROM articles a
				INNER JOIN authors au ON au.id = a.author_id
				WHERE a.search_vector @@ (
					websearch_to_tsquery('simple', $1) ||
					websearch_to_tsquery('english', $1)
				)
				ORDER BY a.created_at DESC, a.id DESC
				LIMIT $2
			`, params.Query, fetchLimit)
		} else {
			rows, err = r.pool.Query(ctx, `
				SELECT
					a.id,
					a.title,
					a.body,
					a.created_at,
					au.id,
					au.name
				FROM articles a
				INNER JOIN authors au ON au.id = a.author_id
				WHERE a.search_vector @@ (
					websearch_to_tsquery('simple', $1) ||
					websearch_to_tsquery('english', $1)
				)
				  AND (a.created_at, a.id) < ($2, $3)
				ORDER BY a.created_at DESC, a.id DESC
				LIMIT $4
			`, params.Query, cursor.CreatedAt, cursor.ID, fetchLimit)
		}

	// Kasus 3: Kombinasi filter author + pencarian kata kunci
	case hasAuthor && hasQuery:
		if !hasCursor {
			rows, err = r.pool.Query(ctx, `
				SELECT
					lat.id,
					lat.title,
					lat.body,
					lat.created_at,
					au.id,
					au.name
				FROM authors au
				CROSS JOIN LATERAL (
					SELECT a.id, a.title, a.body, a.created_at
					FROM articles a
					WHERE a.author_id = au.id
					  AND a.search_vector @@ (
						  websearch_to_tsquery('simple', $2) ||
						  websearch_to_tsquery('english', $2)
					  )
					ORDER BY a.created_at DESC, a.id DESC
					LIMIT $3
				) lat
				WHERE LOWER(au.name) = LOWER($1)
				ORDER BY lat.created_at DESC, lat.id DESC
				LIMIT $3
			`, params.Author, params.Query, fetchLimit)
		} else {
			rows, err = r.pool.Query(ctx, `
				SELECT
					lat.id,
					lat.title,
					lat.body,
					lat.created_at,
					au.id,
					au.name
				FROM authors au
				CROSS JOIN LATERAL (
					SELECT a.id, a.title, a.body, a.created_at
					FROM articles a
					WHERE a.author_id = au.id
					  AND a.search_vector @@ (
						  websearch_to_tsquery('simple', $2) ||
						  websearch_to_tsquery('english', $2)
					  )
					  AND (a.created_at, a.id) < ($3, $4)
					ORDER BY a.created_at DESC, a.id DESC
					LIMIT $5
				) lat
				WHERE LOWER(au.name) = LOWER($1)
				ORDER BY lat.created_at DESC, lat.id DESC
				LIMIT $5
			`, params.Author, params.Query, cursor.CreatedAt, cursor.ID, fetchLimit)
		}

	// Kasus 4: Unfiltered list (artikel terbaru)
	default:
		if !hasCursor {
			rows, err = r.pool.Query(ctx, `
				SELECT
					a.id,
					a.title,
					a.body,
					a.created_at,
					au.id,
					au.name
				FROM articles a
				INNER JOIN authors au ON au.id = a.author_id
				ORDER BY a.created_at DESC, a.id DESC
				LIMIT $1
			`, fetchLimit)
		} else {
			rows, err = r.pool.Query(ctx, `
				SELECT
					a.id,
					a.title,
					a.body,
					a.created_at,
					au.id,
					au.name
				FROM articles a
				INNER JOIN authors au ON au.id = a.author_id
				WHERE (a.created_at, a.id) < ($1, $2)
				ORDER BY a.created_at DESC, a.id DESC
				LIMIT $3
			`, cursor.CreatedAt, cursor.ID, fetchLimit)
		}
	}

	if err != nil {
		return nil, false, fmt.Errorf("query articles: %w", err)
	}
	defer rows.Close()

	articles := make([]domain.Article, 0, fetchLimit)
	for rows.Next() {
		var item domain.Article
		if err := rows.Scan(
			&item.ID,
			&item.Title,
			&item.Body,
			&item.CreatedAt,
			&item.Author.ID,
			&item.Author.Name,
		); err != nil {
			return nil, false, fmt.Errorf("scan article row: %w", err)
		}
		item.CreatedAt = item.CreatedAt.UTC()
		articles = append(articles, item)
	}

	if err := rows.Err(); err != nil {
		return nil, false, fmt.Errorf("iterate article rows: %w", err)
	}

	hasMore := false
	if len(articles) > params.Limit {
		hasMore = true
		articles = articles[:params.Limit]
	}

	return articles, hasMore, nil
}