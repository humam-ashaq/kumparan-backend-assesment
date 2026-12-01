package handler_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"backend-assesment/internal/database"
	"backend-assesment/internal/domain"
	"backend-assesment/internal/handler"
	"backend-assesment/internal/repository"
	"backend-assesment/internal/service"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
)

type testEnv struct {
	server *httptest.Server
	pool   *pgxpool.Pool
	rdb    *redis.Client
}

func setupIntegrationEnv(t *testing.T) *testEnv {
	t.Helper()

	if os.Getenv("SKIP_INTEGRATION") == "1" {
		t.Skip("SKIP_INTEGRATION=1 set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	adminDSN := getEnvOrDefault("TEST_ADMIN_DATABASE_URL", "postgres://app_user:app_password@localhost:5432/postgres?sslmode=disable")
	testDSN := getEnvOrDefault("TEST_DATABASE_URL", "postgres://app_user:app_password@localhost:5432/article_test_db?sslmode=disable")
	redisAddr := getEnvOrDefault("TEST_REDIS_ADDR", "localhost:6379")

	if err := ensureDatabaseExists(ctx, adminDSN, "article_test_db"); err != nil {
		t.Skipf("skipping integration test (postgres unavailable): %v", err)
	}

	pool, err := database.NewPostgresPool(ctx, testDSN)
	if err != nil {
		t.Skipf("skipping integration test (cannot connect to test db): %v", err)
	}

	// Gunakan Redis DB 15 khusus pengujian agar tidak mengganggu cache utama
	rdb, err := database.NewRedisClient(ctx, redisAddr, "", 15)
	if err != nil {
		pool.Close()
		t.Skipf("skipping integration test (redis unavailable): %v", err)
	}

	if err := applyMigrations(ctx, pool); err != nil {
		pool.Close()
		_ = rdb.Close()
		t.Fatalf("failed to apply migrations: %v", err)
	}

	// Bersihkan tabel & cache sebelum setiap test case berjalan
	if _, err := pool.Exec(ctx, "TRUNCATE TABLE articles, authors CASCADE"); err != nil {
		pool.Close()
		_ = rdb.Close()
		t.Fatalf("failed to truncate tables: %v", err)
	}
	if err := rdb.FlushDB(ctx).Err(); err != nil {
		pool.Close()
		_ = rdb.Close()
		t.Fatalf("failed to flush test redis db: %v", err)
	}

	repo := repository.NewArticleRepository(pool)
	svc := service.NewArticleService(repo, rdb)
	h := handler.NewArticleHandler(svc)

	mux := http.NewServeMux()
	h.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)

	t.Cleanup(func() {
		srv.Close()
		pool.Close()
		_ = rdb.Close()
	})

	return &testEnv{
		server: srv,
		pool:   pool,
		rdb:    rdb,
	}
}

func ensureDatabaseExists(ctx context.Context, adminDSN, dbName string) error {
	adminPool, err := pgxpool.New(ctx, adminDSN)
	if err != nil {
		return err
	}
	defer adminPool.Close()

	var exists bool
	err = adminPool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname = $1)", dbName).Scan(&exists)
	if err != nil {
		return err
	}
	if !exists {
		_, err = adminPool.Exec(ctx, fmt.Sprintf("CREATE DATABASE %s", dbName))
		if err != nil {
			return err
		}
	}
	return nil
}

func applyMigrations(ctx context.Context, pool *pgxpool.Pool) error {
	_, currentFile, _, _ := runtime.Caller(0)
	migrationsDir := filepath.Join(filepath.Dir(currentFile), "..", "..", "migrations")

	files := []string{"001_init.sql", "002_optimize_indexes.sql"}
	for _, f := range files {
		sqlBytes, err := os.ReadFile(filepath.Join(migrationsDir, f))
		if err != nil {
			return fmt.Errorf("read %s: %w", f, err)
		}
		if _, err := pool.Exec(ctx, string(sqlBytes)); err != nil {
			return fmt.Errorf("exec %s: %w", f, err)
		}
	}
	return nil
}

func getEnvOrDefault(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

func (e *testEnv) postArticle(t *testing.T, payload domain.CreateArticleRequest) domain.Article {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal create payload: %v", err)
	}

	resp, err := e.server.Client().Post(e.server.URL+"/articles", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("POST /articles failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("POST /articles expected 201, got %d", resp.StatusCode)
	}

	var created domain.Article
	if err := json.NewDecoder(resp.Body).Decode(&created); err != nil {
		t.Fatalf("decode created article: %v", err)
	}
	return created
}

func (e *testEnv) getArticles(t *testing.T, query url.Values) domain.ArticleListResponse {
	t.Helper()
	endpoint := e.server.URL + "/articles"
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	resp, err := e.server.Client().Get(endpoint)
	if err != nil {
		t.Fatalf("GET %s failed: %v", endpoint, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET %s expected 200, got %d", endpoint, resp.StatusCode)
	}

	var listResp domain.ArticleListResponse
	if err := json.NewDecoder(resp.Body).Decode(&listResp); err != nil {
		t.Fatalf("decode list response: %v", err)
	}
	return listResp
}

func (e *testEnv) patchArticle(t *testing.T, id string, payload domain.UpdateArticleRequest) domain.Article {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal update payload: %v", err)
	}

	req, err := http.NewRequest(http.MethodPatch, e.server.URL+"/articles/"+id, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build PATCH request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.server.Client().Do(req)
	if err != nil {
		t.Fatalf("PATCH /articles/%s failed: %v", id, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("PATCH /articles/%s expected 200, got %d", id, resp.StatusCode)
	}

	var updated domain.Article
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatalf("decode updated article: %v", err)
	}
	return updated
}

// Skenario 1: Membuat artikel baru via POST /articles dan memastikan muncul paling atas di GET /articles
func TestIntegration_CreateArticleAppearsNewestFirst(t *testing.T) {
	env := setupIntegrationEnv(t)

	older := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-01",
		AuthorName: "Andi Pratama",
		Title:      "Artikel Pertama",
		Body:       "Isi artikel pertama.",
	})
	time.Sleep(5 * time.Millisecond)

	// Isi cache halaman pertama terlebih dahulu untuk memverifikasi invalidasi cache setelah POST
	initialList := env.getArticles(t, url.Values{"limit": {"10"}})
	if len(initialList.Data) != 1 || initialList.Data[0].ID != older.ID {
		t.Fatalf("expected 1 initial article (%s), got %+v", older.ID, initialList.Data)
	}

	newest := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-02",
		AuthorName: "Rina Wijaya",
		Title:      "Artikel Terbaru",
		Body:       "Isi artikel terbaru setelah invalidasi cache.",
	})

	afterPostList := env.getArticles(t, url.Values{"limit": {"10"}})
	if len(afterPostList.Data) != 2 {
		t.Fatalf("expected 2 articles, got %d", len(afterPostList.Data))
	}

	if afterPostList.Data[0].ID != newest.ID {
		t.Errorf("expected newest article %q at index 0, got %q", newest.ID, afterPostList.Data[0].ID)
	}
	if afterPostList.Data[1].ID != older.ID {
		t.Errorf("expected older article %q at index 1, got %q", older.ID, afterPostList.Data[1].ID)
	}
}

// Skenario 2: Filter author saat ada 2 author.id berbeda dengan author.name sama persis
func TestIntegration_FilterDuplicateAuthorNames(t *testing.T) {
	env := setupIntegrationEnv(t)

	artBudi1 := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-budi-jakarta",
		AuthorName: "Budi Santoso",
		Title:      "Tulisan Budi Pertama",
		Body:       "Konten dari Budi Santoso ID pertama.",
	})
	time.Sleep(3 * time.Millisecond)

	// Author pembanding dengan nama berbeda (tidak boleh ikut muncul)
	_ = env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-siti",
		AuthorName: "Siti Rahmawati",
		Title:      "Tulisan Siti",
		Body:       "Konten dari penulis lain.",
	})
	time.Sleep(3 * time.Millisecond)

	artBudi2 := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-budi-tegal",
		AuthorName: "Budi Santoso",
		Title:      "Tulisan Budi Kedua",
		Body:       "Konten dari Budi Santoso ID kedua.",
	})

	// Uji pencarian case-insensitive
	resp := env.getArticles(t, url.Values{
		"author": {"budi santoso"},
		"limit":  {"10"},
	})

	if len(resp.Data) != 2 {
		t.Fatalf("expected 2 articles for duplicate author name 'Budi Santoso', got %d", len(resp.Data))
	}

	// Urutan terbaru harus menempatkan artBudi2 di atas artBudi1
	if resp.Data[0].ID != artBudi2.ID || resp.Data[1].ID != artBudi1.ID {
		t.Errorf("unexpected ordering: got [%s, %s], want [%s, %s]",
			resp.Data[0].ID, resp.Data[1].ID, artBudi2.ID, artBudi1.ID)
	}

	seenAuthorIDs := map[string]bool{}
	for _, item := range resp.Data {
		if item.Author.Name != "Budi Santoso" {
			t.Errorf("expected author.name 'Budi Santoso', got %q", item.Author.Name)
		}
		seenAuthorIDs[item.Author.ID] = true
	}

	if !seenAuthorIDs["author-budi-jakarta"] || !seenAuthorIDs["author-budi-tegal"] {
		t.Errorf("expected both distinct author IDs in response, got %+v", seenAuthorIDs)
	}
}

// Skenario 3: Pencarian full-text bilingual (Indonesia berimbuhan, Inggris stemmed, dan campuran)
func TestIntegration_BilingualFullTextSearch(t *testing.T) {
	env := setupIntegrationEnv(t)

	artIndo := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-fts-1",
		AuthorName: "Penulis Satu",
		Title:      "Kebijakan Pertumbuhan Ekonomi Daerah",
		Body:       "Pembangunan infrastruktur sering memakan anggaran belanja modal.",
	})
	time.Sleep(3 * time.Millisecond)

	artEng := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-fts-2",
		AuthorName: "Penulis Dua",
		Title:      "Distributed Microservices Running on Cloud",
		Body:       "Modern container technology improves system resilience.",
	})
	time.Sleep(3 * time.Millisecond)

	artMixed := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-fts-3",
		AuthorName: "Penulis Tiga",
		Title:      "Strategi Kebijakan Cloud Technology",
		Body:       "Pertumbuhan trafik aplikasi berlari cepat saat jam sibuk.",
	})

	// 3A. Kata kunci Bahasa Indonesia berimbuhan ("kebijakan")
	resIndo := env.getArticles(t, url.Values{"query": {"kebijakan"}})
	if len(resIndo.Data) != 2 {
		t.Fatalf("query 'kebijakan' expected 2 matches, got %d", len(resIndo.Data))
	}
	if resIndo.Data[0].ID != artMixed.ID || resIndo.Data[1].ID != artIndo.ID {
		t.Errorf("unexpected matches for 'kebijakan': got [%s, %s]", resIndo.Data[0].ID, resIndo.Data[1].ID)
	}

	// 3B. Kata kunci Bahasa Inggris dengan stemming ("run" cocok dengan "Running")
	resEng := env.getArticles(t, url.Values{"query": {"run"}})
	if len(resEng.Data) != 1 || resEng.Data[0].ID != artEng.ID {
		t.Fatalf("query 'run' expected 1 stemmed match (%s), got %+v", artEng.ID, resEng.Data)
	}

	// 3C. Campuran Bahasa Indonesia + Bahasa Inggris ("pertumbuhan technology")
	resMixed := env.getArticles(t, url.Values{"query": {"pertumbuhan technology"}})
	if len(resMixed.Data) != 1 || resMixed.Data[0].ID != artMixed.ID {
		t.Fatalf("query 'pertumbuhan technology' expected 1 match (%s), got %+v", artMixed.ID, resMixed.Data)
	}
}

// Skenario 4: PATCH /articles/{id} mengubah title/body & search index tanpa mengubah created_at
func TestIntegration_PatchArticlePreservesCreatedAtAndUpdatesSearch(t *testing.T) {
	env := setupIntegrationEnv(t)

	created := env.postArticle(t, domain.CreateArticleRequest{
		AuthorID:   "author-patch",
		AuthorName: "Dimas Saputra",
		Title:      "Judul Lama Monolith",
		Body:       "Arsitektur lama berbasis server tunggal.",
	})

	// Pastikan pencarian awal menemukan kata kunci lama dan menghangatkan cache
	beforeSearch := env.getArticles(t, url.Values{"query": {"monolith"}})
	if len(beforeSearch.Data) != 1 || beforeSearch.Data[0].ID != created.ID {
		t.Fatalf("expected initial search for 'monolith' to match %s", created.ID)
	}

	time.Sleep(15 * time.Millisecond)

	newTitle := "Migrasi ke Golang Microservices"
	newBody := "Menggunakan pgx dan Redis untuk performa tinggi."
	updated := env.patchArticle(t, created.ID, domain.UpdateArticleRequest{
		Title: &newTitle,
		Body:  &newBody,
	})

	if updated.Title != newTitle {
		t.Errorf("title not updated: got %q, want %q", updated.Title, newTitle)
	}
	if updated.Body != newBody {
		t.Errorf("body not updated: got %q, want %q", updated.Body, newBody)
	}
	if !updated.CreatedAt.Equal(created.CreatedAt) {
		t.Errorf("created_at must remain unchanged: got %v, want %v", updated.CreatedAt, created.CreatedAt)
	}

	// Kata kunci lama tidak boleh lagi ditemukan
	oldQueryRes := env.getArticles(t, url.Values{"query": {"monolith"}})
	if len(oldQueryRes.Data) != 0 {
		t.Errorf("expected 0 results for old keyword 'monolith', got %d", len(oldQueryRes.Data))
	}

	// Kata kunci baru langsung ditemukan di search_vector
	newQueryRes := env.getArticles(t, url.Values{"query": {"microservices"}})
	if len(newQueryRes.Data) != 1 || newQueryRes.Data[0].ID != created.ID {
		t.Errorf("expected updated article %s to match 'microservices', got %+v", created.ID, newQueryRes.Data)
	}
}

// Skenario 5: Konsistensi cursor pagination tanpa item terlewat atau terduplikasi antar halaman
func TestIntegration_CursorPaginationConsistency(t *testing.T) {
	env := setupIntegrationEnv(t)

	const totalItems = 15
	const pageSize = 4

	expectedOrder := make([]string, 0, totalItems)
	for i := 1; i <= totalItems; i++ {
		art := env.postArticle(t, domain.CreateArticleRequest{
			ID:         fmt.Sprintf("art-page-%02d", i),
			AuthorID:   "author-pag",
			AuthorName: "Nadia Putri",
			Title:      fmt.Sprintf("Artikel Pagination Ke-%02d", i),
			Body:       "Konten pengujian konsistensi keyset cursor pagination.",
		})
		expectedOrder = append(expectedOrder, art.ID)
		time.Sleep(2 * time.Millisecond)
	}

	// Balik urutan expectedOrder karena GET /articles mengembalikan newest-first
	for i, j := 0, len(expectedOrder)-1; i < j; i, j = i+1, j-1 {
		expectedOrder[i], expectedOrder[j] = expectedOrder[j], expectedOrder[i]
	}

	collectedIDs := make([]string, 0, totalItems)
	seen := make(map[string]int, totalItems)
	cursor := ""
	pagesFetched := 0

	for {
		q := url.Values{"limit": {fmt.Sprintf("%d", pageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}

		page := env.getArticles(t, q)
		pagesFetched++

		for _, item := range page.Data {
			seen[item.ID]++
			if seen[item.ID] > 1 {
				t.Fatalf("duplicate article %q found on page %d", item.ID, pagesFetched)
			}
			collectedIDs = append(collectedIDs, item.ID)
		}

		if !page.HasMore {
			if page.NextCursor != "" {
				t.Errorf("expected empty next_cursor when has_more is false, got %q", page.NextCursor)
			}
			break
		}

		if page.NextCursor == "" {
			t.Fatalf("expected non-empty next_cursor when has_more is true on page %d", pagesFetched)
		}
		cursor = page.NextCursor

		if pagesFetched > totalItems {
			t.Fatal("pagination loop exceeded maximum expected pages")
		}
	}

	if len(collectedIDs) != totalItems {
		t.Fatalf("expected %d total unique articles across pages, got %d", totalItems, len(collectedIDs))
	}

	if strings.Join(collectedIDs, ",") != strings.Join(expectedOrder, ",") {
		t.Errorf("paginated order mismatch:\ngot : %v\nwant: %v", collectedIDs, expectedOrder)
	}
}
