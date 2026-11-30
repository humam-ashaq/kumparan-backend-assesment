package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	totalAuthors        = 15_000
	totalArticles       = 1_000_000
	syndicationAuthorID = "author-syndication"
	syndicationName     = "Redaksi Utama"
	syndicationArticles = 300_000
	maxLongTailArticles = 99 // wajib di bawah 100 artikel per author long-tail
	progressInterval    = 100_000
)

type authorRecord struct {
	ID   string
	Name string
}

var (
	// Kelompok author dengan nama persis sama namun author.id berbeda (minimal 5 kelompok)
	duplicateNameGroups = []struct {
		Name  string
		Count int
	}{
		{Name: "Budi Santoso", Count: 4},
		{Name: "Rina Wijaya", Count: 4},
		{Name: "Agus Pratama", Count: 3},
		{Name: "Siti Rahmawati", Count: 3},
		{Name: "Dimas Saputra", Count: 3},
		{Name: "Nadia Putri", Count: 3},
	}

	firstNames = []string{
		"Adi", "Ahmad", "Aisyah", "Andi", "Angga", "Anisa", "Arif", "Ayu",
		"Bagas", "Bayu", "Citra", "Dani", "Dedi", "Dewi", "Dian", "Eka",
		"Fajar", "Farhan", "Fitri", "Galih", "Gita", "Hadi", "Hendra", "Indah",
		"Indra", "Intan", "Irfan", "Joko", "Kartika", "Kurniawan", "Lestari", "Lukman",
		"Maya", "Mega", "Muhammad", "Nanda", "Novi", "Nurul", "Putra", "Putri",
		"Rahmat", "Ratna", "Reza", "Rian", "Ridwan", "Rizky", "Rudi", "Sari",
		"Setiawan", "Sri", "Surya", "Taufik", "Tri", "Wahyu", "Wulan", "Yudi", "Yuni",
	}

	lastNames = []string{
		"Adriansyah", "Akbar", "Alamsyah", "Anggraini", "Ardiansyah", "Astuti", "Basuki",
		"Cahyono", "Darmawan", "Effendi", "Fadillah", "Firmansyah", "Gunawan", "Hakim",
		"Halim", "Handayani", "Haryanto", "Hermawan", "Hidayat", "Irawan", "Iskandar",
		"Kurnia", "Kusuma", "Lesmana", "Mahendra", "Maulana", "Mulyadi", "Nugraha",
		"Nugroho", "Oktaviani", "Pangestu", "Permana", "Prabowo", "Prasetyo", "Purnama",
		"Ramadhan", "Rosyid", "Salim", "Santosa", "Saputri", "Setyawan", "Siregar",
		"Subagyo", "Sudrajat", "Suharto", "Sulistyo", "Supriyadi", "Suryadi", "Susanto",
		"Syahputra", "Tanjung", "Utami", "Wibowo", "Wicaksono", "Widodo", "Yulianto",
	}

	// Frasa & kalimat campuran Bahasa Indonesia (termasuk kata berimbuhan) dan Bahasa Inggris
	titleTemplates = []string{
		"Analisis %s dan Dampak %s Terhadap Ekosistem Digital",
		"Strategi %s dalam Meningkatkan %s di Era Modern",
		"Mengukur %s Sistem Saat Beban Kerja %s Secara Bersamaan",
		"Evaluasi %s Baru untuk Mendukung %s Berkelanjutan",
		"Tantangan %s Infrastruktur dan Masa Depan %s Global",
		"Implementasi %s Modern pada Arsitektur %s Skala Besar",
		"Bagaimana %s Memengaruhi %s dan Efisiensi Operasional",
		"Studi Kasus %s: Optimalisasi %s di Lingkungan Produksi",
	}

	indoAffixedTerms = []string{
		"memakan waktu komputasi",
		"berlari di atas cluster",
		"kebijakan fiskal nasional",
		"pertumbuhan ekonomi digital",
		"pembangunan infrastruktur cloud",
		"pengembangan sistem terdistribusi",
		"perubahan perilaku pengguna",
		"penerapan tata kelola data",
		"mengoptimalkan kinerja layanan",
		"mempercepat pemrosesan transaksi",
	}

	englishKeywords = []string{
		"running distributed workloads",
		"modern cloud technology",
		"digital economy resilience",
		"strict security policy",
		"high-throughput backend architecture",
		"real-time data streaming",
		"database indexing performance",
		"automated container orchestration",
		"low-latency caching strategy",
		"sustainable software engineering",
	}

	bodyParagraphs = []string{
		"Transformasi digital sering kali memakan sumber daya komputasi yang besar ketika layanan harus tetap berlari stabil di bawah lonjakan trafik. Penerapan modern cloud technology menjadi fondasi utama agar latensi tetap rendah.",
		"Dari sisi makro, kebijakan regulasi yang adaptif sangat menentukan arah pertumbuhan sektor teknologi. Para pelaku industri memadukan prinsip digital economy resilience dengan praktik rekayasa perangkat lunak yang terukur.",
		"Tim engineering perlu mengevaluasi setiap policy keamanan dan kapasitas penyimpanan sebelum merilis pembaruan sistem. Proses running benchmark secara berkala membantu mendeteksi bottleneck pada kueri database maupun cache.",
		"Perubahan arsitektur menuju microservices menuntut pengembangan observability yang menyeluruh. Tanpa pemantauan metrik yang akurat, proses debugging akan memakan waktu lebih lama saat terjadi degradasi performa.",
		"Kolaborasi lintas tim mempercepat pertumbuhan inovasi produk sekaligus menjaga keandalan operasional harian. Keseimbangan antara kecepatan rilis fitur baru dan kepatuhan terhadap governance policy menjadi kunci keberlanjutan.",
	}
)

// articleCopySource mengimplementasikan pgx.CopyFromSource untuk streaming 1 juta baris
// dengan alokasi memori minimal dan logging progress setiap 100.000 baris.
type articleCopySource struct {
	authorPool     []string
	idx            int
	startTime      time.Time
	baseTime       time.Time
	oneYearSeconds int64
	rng            *rand.Rand
}

func newArticleCopySource(authorPool []string, seed uint64) *articleCopySource {
	return &articleCopySource{
		authorPool:     authorPool,
		idx:            -1,
		startTime:      time.Now(),
		baseTime:       time.Now().UTC(),
		oneYearSeconds: int64(365 * 24 * time.Hour / time.Second),
		rng:            rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15)),
	}
}

func (s *articleCopySource) Next() bool {
	s.idx++
	if s.idx >= len(s.authorPool) {
		return false
	}

	inserted := s.idx + 1
	if inserted%progressInterval == 0 {
		elapsed := time.Since(s.startTime)
		rate := float64(inserted) / elapsed.Seconds()
		log.Printf("[PROGRESS] %d / %d artikel diproses (%.0f baris/detik, elapsed: %s)",
			inserted, len(s.authorPool), rate, elapsed.Round(time.Millisecond))
	}

	return true
}

func (s *articleCopySource) Values() ([]any, error) {
	id := fmt.Sprintf("art-%07d", s.idx+1)
	authorID := s.authorPool[s.idx]

	tmpl := titleTemplates[s.rng.IntN(len(titleTemplates))]
	indoTerm := indoAffixedTerms[s.rng.IntN(len(indoAffixedTerms))]
	engTerm := englishKeywords[s.rng.IntN(len(englishKeywords))]

	var title string
	if s.idx%2 == 0 {
		title = fmt.Sprintf(tmpl+" (#%d)", capitalize(indoTerm), engTerm, s.idx+1)
	} else {
		title = fmt.Sprintf(tmpl+" (#%d)", capitalize(engTerm), indoTerm, s.idx+1)
	}

	// Gabungkan 3 paragraf acak untuk menghasilkan konten campuran ID & EN yang kaya
	p1 := bodyParagraphs[s.rng.IntN(len(bodyParagraphs))]
	p2 := bodyParagraphs[s.rng.IntN(len(bodyParagraphs))]
	p3 := bodyParagraphs[s.rng.IntN(len(bodyParagraphs))]
	body := p1 + "\n\n" + p2 + "\n\n" + p3

	randomOffset := time.Duration(s.rng.Int64N(s.oneYearSeconds)) * time.Second
	createdAt := s.baseTime.Add(-randomOffset)

	return []any{id, authorID, title, body, createdAt}, nil
}

func (s *articleCopySource) Err() error {
	return nil
}

func capitalize(str string) string {
	if str == "" {
		return ""
	}
	return strings.ToUpper(str[:1]) + str[1:]
}

func generateAuthors(rng *rand.Rand) []authorRecord {
	authors := make([]authorRecord, 0, totalAuthors)

	// 1. Akun sindikasi utama (index 0)
	authors = append(authors, authorRecord{
		ID:   syndicationAuthorID,
		Name: syndicationName,
	})

	// 2. Kelompok author dengan nama persis sama namun author.id berbeda
	dupSeq := 1
	for _, grp := range duplicateNameGroups {
		for i := 0; i < grp.Count; i++ {
			authors = append(authors, authorRecord{
				ID:   fmt.Sprintf("author-dup-%03d", dupSeq),
				Name: grp.Name,
			})
			dupSeq++
		}
	}

	// 3. Sisa author long-tail hingga genap 15.000 author
	for len(authors) < totalAuthors {
		seq := len(authors)
		fn := firstNames[rng.IntN(len(firstNames))]
		ln := lastNames[rng.IntN(len(lastNames))]
		authors = append(authors, authorRecord{
			ID:   fmt.Sprintf("author-%05d", seq),
			Name: fmt.Sprintf("%s %s", fn, ln),
		})
	}

	return authors
}

func buildSkewedAuthorPool(authors []authorRecord, rng *rand.Rand) []string {
	longTailAuthors := authors[1:] // selain author-syndication
	numLongTail := len(longTailAuthors)
	remainingArticles := totalArticles - syndicationArticles // 700.000 artikel

	// Alokasikan jumlah artikel awal secara acak pada rentang [20, 75] per author long-tail
	counts := make([]int, numLongTail)
	currentSum := 0
	for i := range counts {
		c := 20 + rng.IntN(56)
		counts[i] = c
		currentSum += c
	}

	// Sesuaikan selisih agar total tepat 700.000 dan setiap author tetap di rentang [1, 99]
	for currentSum < remainingArticles {
		idx := rng.IntN(numLongTail)
		if counts[idx] < maxLongTailArticles {
			counts[idx]++
			currentSum++
		}
	}
	for currentSum > remainingArticles {
		idx := rng.IntN(numLongTail)
		if counts[idx] > 1 {
			counts[idx]--
			currentSum--
		}
	}

	// Susun slice 1.000.000 author_id lalu acak urutannya agar distribusi timestamp merata
	pool := make([]string, 0, totalArticles)
	for i := 0; i < syndicationArticles; i++ {
		pool = append(pool, syndicationAuthorID)
	}
	for i, au := range longTailAuthors {
		for j := 0; j < counts[i]; j++ {
			pool = append(pool, au.ID)
		}
	}

	rng.Shuffle(len(pool), func(i, j int) {
		pool[i], pool[j] = pool[j], pool[i]
	})

	return pool
}

func main() {
	defaultDSN := os.Getenv("DATABASE_URL")
	if defaultDSN == "" {
		defaultDSN = "postgres://app_user:app_password@localhost:5432/article_db?sslmode=disable"
	}

	dsn := flag.String("dsn", defaultDSN, "PostgreSQL connection string")
	truncate := flag.Bool("truncate", true, "Truncate tabel authors & articles sebelum seeding")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	pool, err := pgxpool.New(ctx, *dsn)
	if err != nil {
		log.Fatalf("Gagal membuat connection pool: %v", err)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		log.Fatalf("Gagal terhubung ke PostgreSQL: %v", err)
	}

	totalStart := time.Now()
	rng := rand.New(rand.NewPCG(42, 2026))

	if *truncate {
		log.Println("Membersihkan data lama (TRUNCATE authors, articles)...")
		if _, err := pool.Exec(ctx, "TRUNCATE TABLE articles, authors CASCADE"); err != nil {
			log.Fatalf("Gagal truncate tabel: %v", err)
		}
	}

	// Tahap 1: Insert 15.000 Authors menggunakan pgx.CopyFrom
	authors := generateAuthors(rng)
	authorRows := make([][]any, len(authors))
	for i, au := range authors {
		authorRows[i] = []any{au.ID, au.Name}
	}

	log.Printf("Memulai seeding %d authors...", len(authors))
	copiedAuthors, err := pool.CopyFrom(
		ctx,
		pgx.Identifier{"authors"},
		[]string{"id", "name"},
		pgx.CopyFromRows(authorRows),
	)
	if err != nil {
		log.Fatalf("Gagal CopyFrom authors: %v", err)
	}
	log.Printf("Selesai insert %d authors.", copiedAuthors)

	// Tahap 2: Insert 1.000.000 Articles menggunakan streaming pgx.CopyFrom
	log.Println("Menyiapkan distribusi skewed 1.000.000 artikel...")
	authorPool := buildSkewedAuthorPool(authors, rng)
	articleSrc := newArticleCopySource(authorPool, 20261130)

	log.Println("Memulai streaming CopyFrom untuk 1.000.000 artikel...")
	copiedArticles, err := pool.CopyFrom(
		ctx,
		pgx.Identifier{"articles"},
		[]string{"id", "author_id", "title", "body", "created_at"},
		articleSrc,
	)
	if err != nil {
		log.Fatalf("Gagal CopyFrom articles: %v", err)
	}

	// Update statistik query planner PostgreSQL setelah bulk insert
	log.Println("Menjalankan ANALYZE pada tabel authors dan articles...")
	if _, err := pool.Exec(ctx, "ANALYZE authors; ANALYZE articles;"); err != nil {
		log.Printf("Peringatan: gagal menjalankan ANALYZE: %v", err)
	}

	// Verifikasi ringkasan hasil akhir dari database
	var dbAuthors, dbArticles, dbSyndication, maxLongTail int64
	_ = pool.QueryRow(ctx, "SELECT COUNT(*) FROM authors").Scan(&dbAuthors)
	_ = pool.QueryRow(ctx, "SELECT COUNT(*) FROM articles").Scan(&dbArticles)
	_ = pool.QueryRow(ctx, "SELECT COUNT(*) FROM articles WHERE author_id = $1", syndicationAuthorID).Scan(&dbSyndication)
	_ = pool.QueryRow(ctx, `
		SELECT COALESCE(MAX(cnt), 0) FROM (
			SELECT COUNT(*) AS cnt
			FROM articles
			WHERE author_id <> $1
			GROUP BY author_id
		) sub
	`, syndicationAuthorID).Scan(&maxLongTail)

	fmt.Println("\n==========================================")
	fmt.Println("         RINGKASAN SEEDING SELESAI        ")
	fmt.Println("==========================================")
	fmt.Printf("Total Durasi             : %s\n", time.Since(totalStart).Round(time.Millisecond))
	fmt.Printf("Total Authors Tersimpan  : %d baris (inserted: %d)\n", dbAuthors, copiedAuthors)
	fmt.Printf("Total Articles Tersimpan : %d baris (inserted: %d)\n", dbArticles, copiedArticles)
	fmt.Printf("Artikel Redaksi Utama    : %d baris (%.1f%%)\n", dbSyndication, float64(dbSyndication)/float64(dbArticles)*100)
	fmt.Printf("Maks Artikel Long-Tail   : %d baris per author (batas: kurang dari 100)\n", maxLongTail)
	fmt.Printf("Kelompok Nama Duplikat   : %d kelompok\n", len(duplicateNameGroups))
	fmt.Println("==========================================")
}