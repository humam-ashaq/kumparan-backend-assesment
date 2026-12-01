package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"backend-assesment/internal/domain"
	"backend-assesment/internal/repository"

	"github.com/redis/go-redis/v9"
	"golang.org/x/sync/singleflight"
)

const (
	firstPageCacheTTL = 8 * time.Second
	cacheVersionKey   = "articles:cache:ver"
	defaultPageLimit  = 20
	maxPageLimit      = 100
)

type ArticleService struct {
	repo *repository.ArticleRepository
	rdb  *redis.Client
	sf   singleflight.Group
}

func NewArticleService(repo *repository.ArticleRepository, rdb *redis.Client) *ArticleService {
	return &ArticleService{
		repo: repo,
		rdb:  rdb,
	}
}

func (s *ArticleService) CreateArticle(ctx context.Context, req domain.CreateArticleRequest) (domain.Article, error) {
	req.ID = strings.TrimSpace(req.ID)
	req.AuthorID = strings.TrimSpace(req.AuthorID)
	req.AuthorName = strings.TrimSpace(req.AuthorName)
	req.Title = strings.TrimSpace(req.Title)
	req.Body = strings.TrimSpace(req.Body)

	if req.AuthorID == "" || req.Title == "" || req.Body == "" {
		return domain.Article{}, fmt.Errorf("%w: author_id, title, and body are required", domain.ErrInvalidInput)
	}

	article, err := s.repo.Create(ctx, req)
	if err != nil {
		return domain.Article{}, err
	}

	s.invalidateCache(ctx)
	return article, nil
}

func (s *ArticleService) UpdateArticle(ctx context.Context, id string, req domain.UpdateArticleRequest) (domain.Article, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return domain.Article{}, fmt.Errorf("%w: article id is required", domain.ErrInvalidInput)
	}

	if req.Title != nil {
		trimmed := strings.TrimSpace(*req.Title)
		if trimmed == "" {
			return domain.Article{}, fmt.Errorf("%w: title cannot be empty", domain.ErrInvalidInput)
		}
		req.Title = &trimmed
	}

	if req.Body != nil {
		trimmed := strings.TrimSpace(*req.Body)
		if trimmed == "" {
			return domain.Article{}, fmt.Errorf("%w: body cannot be empty", domain.ErrInvalidInput)
		}
		req.Body = &trimmed
	}

	if req.Title == nil && req.Body == nil {
		return domain.Article{}, fmt.Errorf("%w: at least one of title or body must be provided", domain.ErrInvalidInput)
	}

	article, err := s.repo.Update(ctx, id, req)
	if err != nil {
		return domain.Article{}, err
	}

	s.invalidateCache(ctx)
	return article, nil
}

func (s *ArticleService) ListArticles(ctx context.Context, params domain.ListArticlesParams) (domain.ArticleListResponse, error) {
	params.Query = strings.TrimSpace(params.Query)
	params.Author = strings.TrimSpace(params.Author)
	params.Cursor = strings.TrimSpace(params.Cursor)

	if params.Limit <= 0 {
		params.Limit = defaultPageLimit
	} else if params.Limit > maxPageLimit {
		params.Limit = maxPageLimit
	}

	var decodedCursor domain.Cursor
	if params.Cursor != "" {
		var err error
		decodedCursor, err = domain.DecodeCursor(params.Cursor)
		if err != nil {
			return domain.ArticleListResponse{}, err
		}
	}

	// Terapkan Redis cache-aside + singleflight untuk halaman pertama (cursor kosong)
	if params.Cursor == "" && s.rdb != nil {
		cacheKey := s.buildFirstPageCacheKey(ctx, params)

		if cached, ok := s.getFromCache(ctx, cacheKey); ok {
			return cached, nil
		}

		// Cegah cache stampede saat trafik melonjak dengan singleflight
		val, err, _ := s.sf.Do(cacheKey, func() (any, error) {
			// Double-check cache setelah memenangkan antrean singleflight
			if cached, ok := s.getFromCache(context.Background(), cacheKey); ok {
				return cached, nil
			}

			// Pisahkan pembatalan dari request pertama agar caller lain tetap terlayani
			dbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()

			resp, err := s.fetchFromDB(dbCtx, params, decodedCursor)
			if err != nil {
				return nil, err
			}

			s.setToCache(dbCtx, cacheKey, resp, firstPageCacheTTL)
			return resp, nil
		})
		if err != nil {
			return domain.ArticleListResponse{}, err
		}

		return val.(domain.ArticleListResponse), nil
	}

	// Halaman lanjutan (dengan cursor) langsung menuju indeks PostgreSQL yang sangat cepat
	return s.fetchFromDB(ctx, params, decodedCursor)
}

func (s *ArticleService) fetchFromDB(ctx context.Context, params domain.ListArticlesParams, cursor domain.Cursor) (domain.ArticleListResponse, error) {
	articles, hasMore, err := s.repo.List(ctx, params, cursor)
	if err != nil {
		return domain.ArticleListResponse{}, err
	}

	var nextCursor string
	if hasMore && len(articles) > 0 {
		last := articles[len(articles)-1]
		nextCursor = domain.EncodeCursor(last.CreatedAt, last.ID)
	}

	return domain.ArticleListResponse{
		Data:       articles,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}, nil
}

func (s *ArticleService) buildFirstPageCacheKey(ctx context.Context, params domain.ListArticlesParams) string {
	ver := "1"
	if v, err := s.rdb.Get(ctx, cacheVersionKey).Result(); err == nil && v != "" {
		ver = v
	}

	normAuthor := strings.ToLower(params.Author)
	normQuery := strings.ToLower(params.Query)

	return fmt.Sprintf(
		"articles:v%s:first:limit=%d:author=%s:query=%s",
		ver,
		params.Limit,
		normAuthor,
		normQuery,
	)
}

func (s *ArticleService) getFromCache(ctx context.Context, key string) (domain.ArticleListResponse, bool) {
	raw, err := s.rdb.Get(ctx, key).Bytes()
	if err != nil {
		if !errors.Is(err, redis.Nil) {
			slog.Warn("redis get failed, falling back to db", "key", key, "error", err)
		}
		return domain.ArticleListResponse{}, false
	}

	var resp domain.ArticleListResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		slog.Warn("redis payload unmarshal failed", "key", key, "error", err)
		return domain.ArticleListResponse{}, false
	}

	return resp, true
}

func (s *ArticleService) setToCache(ctx context.Context, key string, resp domain.ArticleListResponse, ttl time.Duration) {
	payload, err := json.Marshal(resp)
	if err != nil {
		return
	}
	if err := s.rdb.Set(ctx, key, payload, ttl).Err(); err != nil {
		slog.Warn("redis set failed", "key", key, "error", err)
	}
}

func (s *ArticleService) invalidateCache(ctx context.Context) {
	if s.rdb == nil {
		return
	}
	invCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()

	// O(1) atomic version bump: langsung menginvalidasi semua key halaman pertama
	if err := s.rdb.Incr(invCtx, cacheVersionKey).Err(); err != nil {
		slog.Warn("redis cache invalidation failed", "error", err)
	}
}