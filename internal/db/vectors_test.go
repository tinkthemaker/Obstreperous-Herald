package db_test

import (
	"context"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/obra/edition/internal/db"
)

func insertArticleWithEmbedding(t *testing.T, ctx context.Context, d *db.DB, feedID int64, guid string, publishedAt time.Time, model string, vec []float32) int64 {
	t.Helper()
	articleID := insertArticle(t, ctx, d, feedID, guid, guid, db.FormatTime(publishedAt))
	if _, err := d.Exec(ctx, `
		INSERT INTO article_embeddings (article_id, model, dims, embedding, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		articleID, model, len(vec), db.EncodeVector(vec), db.FormatTime(publishedAt)); err != nil {
		t.Fatalf("insert embedding for %s: %v", guid, err)
	}
	return articleID
}

func bruteForceMatches(query []float32, vectors [][]float32, ids []int64, limit int, keep func(i int) bool) []db.VectorMatch {
	matches := make([]db.VectorMatch, 0, len(vectors))
	for i := range vectors {
		if keep != nil && !keep(i) {
			continue
		}
		matches = append(matches, db.VectorMatch{
			ArticleID:  ids[i],
			Similarity: db.CosineSimilarity(query, vectors[i]),
		})
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Similarity != matches[j].Similarity {
			return matches[i].Similarity > matches[j].Similarity
		}
		return matches[i].ArticleID < matches[j].ArticleID
	})
	if len(matches) > limit {
		matches = matches[:limit]
	}
	return matches
}

func assertMatchesEqual(t *testing.T, label string, got, want []db.VectorMatch) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d matches, want %d (got %v)", label, len(got), len(want), got)
	}
	for i := range want {
		if got[i].ArticleID != want[i].ArticleID {
			t.Errorf("%s: match %d ID = %d, want %d", label, i, got[i].ArticleID, want[i].ArticleID)
		}
		if math.Abs(got[i].Similarity-want[i].Similarity) > 1e-9 {
			t.Errorf("%s: match %d similarity = %.12f, want %.12f",
				label, i, got[i].Similarity, want[i].Similarity)
		}
	}
}

func assertApproxMatchesEqual(t *testing.T, label string, got, want []db.VectorMatch, tolerance float64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: got %d matches, want %d (got %v)", label, len(got), len(want), got)
	}
	for i := range want {
		if got[i].ArticleID != want[i].ArticleID {
			t.Errorf("%s: match %d ID = %d, want %d", label, i, got[i].ArticleID, want[i].ArticleID)
		}
		if math.Abs(got[i].Similarity-want[i].Similarity) > tolerance {
			t.Errorf("%s: match %d similarity = %.9f, want %.9f",
				label, i, got[i].Similarity, want[i].Similarity)
		}
	}
}

func TestVectorEncodingAndMath(t *testing.T) {
	vec := []float32{1.5, -2.25, 0, 0.125}
	blob := db.EncodeVector(vec)
	if len(blob) != 4*len(vec) {
		t.Fatalf("EncodeVector length = %d, want %d", len(blob), 4*len(vec))
	}
	decoded, err := db.DecodeVector(blob)
	if err != nil {
		t.Fatalf("DecodeVector: %v", err)
	}
	if len(decoded) != len(vec) {
		t.Fatalf("decoded length = %d, want %d", len(decoded), len(vec))
	}
	for i := range vec {
		if decoded[i] != vec[i] {
			t.Errorf("decoded[%d] = %v, want %v", i, decoded[i], vec[i])
		}
	}
	if got := db.EncodeVector(nil); got != nil {
		t.Errorf("EncodeVector(nil) = %v, want nil", got)
	}
	if got := db.EncodeVector([]float32{}); got != nil {
		t.Errorf("EncodeVector(empty) = %v, want nil", got)
	}
	if got, err := db.DecodeVector(nil); got != nil || err != nil {
		t.Errorf("DecodeVector(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	if _, err := db.DecodeVector([]byte{1, 2, 3}); err == nil {
		t.Error("DecodeVector accepted a 3-byte blob")
	}
	if _, err := db.DecodeVector([]byte{1, 2, 3, 4, 5}); err == nil {
		t.Error("DecodeVector accepted a 5-byte blob")
	}

	if got := db.CosineSimilarity([]float32{1, 2, 3}, []float32{1, 2, 3}); math.Abs(got-1) > 1e-12 {
		t.Errorf("identical cosine = %v, want 1", got)
	}
	if got := db.CosineSimilarity([]float32{1, 0}, []float32{-1, 0}); math.Abs(got+1) > 1e-12 {
		t.Errorf("opposite cosine = %v, want -1", got)
	}
	if got := db.CosineSimilarity([]float32{1, 0}, []float32{0, 1}); math.Abs(got) > 1e-12 {
		t.Errorf("orthogonal cosine = %v, want 0", got)
	}
	if got := db.CosineSimilarity([]float32{1, 2}, []float32{1, 2, 3}); got != 0 {
		t.Errorf("mismatched-length cosine = %v, want 0", got)
	}
	if got := db.CosineSimilarity(nil, nil); got != 0 {
		t.Errorf("empty cosine = %v, want 0", got)
	}
	if got := db.CosineSimilarity([]float32{0, 0}, []float32{1, 1}); got != 0 {
		t.Errorf("zero-norm cosine = %v, want 0", got)
	}

	normalized := db.NormalizeVector([]float32{3, 4})
	if len(normalized) != 2 || math.Abs(float64(normalized[0])-0.6) > 1e-6 || math.Abs(float64(normalized[1])-0.8) > 1e-6 {
		t.Errorf("NormalizeVector([3 4]) = %v, want [0.6 0.8]", normalized)
	}
	if got := db.NormalizeVector([]float32{0, 0}); got != nil {
		t.Errorf("NormalizeVector(zero) = %v, want nil", got)
	}
	if got := db.NormalizeVector(nil); got != nil {
		t.Errorf("NormalizeVector(nil) = %v, want nil", got)
	}
	single := db.NormalizeVector([]float32{-2})
	if len(single) != 1 || single[0] != -1 {
		t.Errorf("NormalizeVector([-2]) = %v, want [-1]", single)
	}
}

func TestUpsertArticleEmbedding(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	articleID := insertArticle(t, ctx, d, feedID, "upsert", "Upsert", db.Now())

	first := []float32{1, 0, 0}
	if err := db.UpsertArticleEmbedding(ctx, d, articleID, "model", first); err != nil {
		t.Fatalf("UpsertArticleEmbedding insert: %v", err)
	}
	var dims int
	var blob []byte
	if err := d.QueryRow(ctx,
		`SELECT dims, embedding FROM article_embeddings WHERE article_id = ? AND model = 'model'`,
		articleID).Scan(&dims, &blob); err != nil {
		t.Fatalf("read embedding: %v", err)
	}
	if dims != len(first) {
		t.Errorf("dims = %d, want %d", dims, len(first))
	}
	decoded, err := db.DecodeVector(blob)
	if err != nil {
		t.Fatalf("decode embedding: %v", err)
	}
	if len(decoded) != 3 || decoded[0] != 1 || decoded[1] != 0 || decoded[2] != 0 {
		t.Errorf("stored embedding = %v, want [1 0 0]", decoded)
	}

	second := []float32{0, 1, 0, 0}
	if err := db.UpsertArticleEmbedding(ctx, d, articleID, "model", second); err != nil {
		t.Fatalf("UpsertArticleEmbedding update: %v", err)
	}
	if got := queryInt64(t, ctx, d,
		`SELECT count(*) FROM article_embeddings WHERE article_id = ? AND model = 'model'`, articleID); got != 1 {
		t.Errorf("embedding rows after upsert = %d, want 1", got)
	}
	if err := d.QueryRow(ctx,
		`SELECT dims, embedding FROM article_embeddings WHERE article_id = ? AND model = 'model'`,
		articleID).Scan(&dims, &blob); err != nil {
		t.Fatalf("read updated embedding: %v", err)
	}
	if dims != len(second) {
		t.Errorf("updated dims = %d, want %d", dims, len(second))
	}
	decoded, err = db.DecodeVector(blob)
	if err != nil {
		t.Fatalf("decode updated embedding: %v", err)
	}
	if len(decoded) != 4 || decoded[1] != 1 {
		t.Errorf("updated embedding = %v, want [0 1 0 0]", decoded)
	}

	// An empty vector must fail clearly instead of reaching SQLite's NOT NULL
	// constraint through a nil BLOB.
	for _, empty := range [][]float32{nil, {}} {
		err := db.UpsertArticleEmbedding(ctx, d, articleID, "empty-model", empty)
		if err == nil {
			t.Error("UpsertArticleEmbedding accepted an empty vector")
		} else if !strings.Contains(err.Error(), "empty vector") {
			t.Errorf("UpsertArticleEmbedding error = %v, want a clear empty-vector error", err)
		}
	}
	if got := queryInt64(t, ctx, d,
		`SELECT count(*) FROM article_embeddings WHERE model = 'empty-model'`); got != 0 {
		t.Errorf("rows for empty-model = %d, want 0", got)
	}
}

func TestVectorIndexAccuracyAndFilters(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")

	const (
		count = 3000 // >= 2048 forces the parallel scan path
		dims  = 64
	)
	model := "accuracy-model"
	rng := rand.New(rand.NewSource(42))

	vectors := make([][]float32, count)
	published := make([]time.Time, count)
	ids := make([]int64, count)
	base := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

	tx, err := d.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	for i := 0; i < count; i++ {
		vec := make([]float32, dims)
		for j := range vec {
			vec[j] = float32(rng.NormFloat64())
		}
		vectors[i] = vec
		published[i] = base.Add(time.Duration(i) * time.Second)
		guid := fmt.Sprintf("acc-%d", i)

		var articleID int64
		if err := tx.WriteQueryRow(ctx, `
			INSERT INTO articles (feed_id, guid, url, title, published_at)
			VALUES (?, ?, ?, ?, ?) RETURNING id`,
			feedID, guid, "https://example.com/articles/"+guid, guid,
			db.FormatTime(published[i])).Scan(&articleID); err != nil {
			t.Fatalf("insert article %d: %v", i, err)
		}
		ids[i] = articleID
		if _, err := tx.Exec(ctx, `
			INSERT INTO article_embeddings (article_id, model, dims, embedding, created_at)
			VALUES (?, ?, ?, ?, ?)`,
			articleID, model, dims, db.EncodeVector(vec), db.FormatTime(published[i])); err != nil {
			t.Fatalf("insert embedding %d: %v", i, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("commit fixture: %v", err)
	}

	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	query := vectors[1234]

	search := func(q db.VectorSearchQuery) []db.VectorMatch {
		t.Helper()
		if q.Model == "" {
			q.Model = model
		}
		if q.Query == nil {
			q.Query = query
		}
		got, err := d.Vectors().SearchArticles(ctx, q)
		if err != nil {
			t.Fatalf("SearchArticles: %v", err)
		}
		if got == nil {
			t.Fatal("SearchArticles returned a nil slice")
		}
		return got
	}

	// Unfiltered top 10 must exactly match brute-force float32 cosine.
	assertMatchesEqual(t, "unfiltered top 10",
		search(db.VectorSearchQuery{Limit: 10}),
		bruteForceMatches(query, vectors, ids, 10, nil))

	// PublishedAfter is inclusive.
	after := published[1000]
	assertMatchesEqual(t, "published after",
		search(db.VectorSearchQuery{Limit: 7, PublishedAfter: &after}),
		bruteForceMatches(query, vectors, ids, 7, func(i int) bool { return i >= 1000 }))

	// PublishedBefore is inclusive by default.
	before := published[2000]
	assertMatchesEqual(t, "published before inclusive",
		search(db.VectorSearchQuery{Limit: 7, PublishedBefore: &before}),
		bruteForceMatches(query, vectors, ids, 7, func(i int) bool { return i <= 2000 }))

	// ExclusiveBefore excludes the boundary.
	assertMatchesEqual(t, "published before exclusive",
		search(db.VectorSearchQuery{Limit: 7, PublishedBefore: &before, ExclusiveBefore: true}),
		bruteForceMatches(query, vectors, ids, 7, func(i int) bool { return i < 2000 }))

	// ExcludeIDs removes matches before ranking.
	excluded := map[int64]struct{}{
		ids[1234]: {},
		ids[42]:   {},
	}
	excludedIDs := func(id int64) bool {
		_, skip := excluded[id]
		return !skip
	}
	wantExcluded := make([]db.VectorMatch, 0, 10)
	for _, m := range bruteForceMatches(query, vectors, ids, count, nil) {
		if excludedIDs(m.ArticleID) {
			wantExcluded = append(wantExcluded, m)
			if len(wantExcluded) == 10 {
				break
			}
		}
	}
	assertMatchesEqual(t, "exclude IDs",
		search(db.VectorSearchQuery{Limit: 10, ExcludeIDs: excluded}),
		wantExcluded)

	// MinSimilarity applies to exact reranked scores when enabled.
	selfOnly := search(db.VectorSearchQuery{Limit: 10, HasMinSimilarity: true, MinSimilarity: 0.99})
	if len(selfOnly) != 1 || selfOnly[0].ArticleID != ids[1234] {
		t.Errorf("MinSimilarity 0.99 matches = %v, want only article %d", selfOnly, ids[1234])
	}
	if math.Abs(selfOnly[0].Similarity-1) > 1e-6 {
		t.Errorf("self similarity = %v, want 1", selfOnly[0].Similarity)
	}

	// Limit 1 returns the exact nearest neighbour.
	topOne := search(db.VectorSearchQuery{Limit: 1})
	if len(topOne) != 1 || topOne[0].ArticleID != ids[1234] {
		t.Errorf("top one = %v, want article %d", topOne, ids[1234])
	}

	// A threshold above every vector yields an empty, non-nil slice.
	noMatches := search(db.VectorSearchQuery{Limit: 5, HasMinSimilarity: true, MinSimilarity: 2})
	if noMatches == nil || len(noMatches) != 0 {
		t.Errorf("MinSimilarity 2 matches = %v, want empty non-nil slice", noMatches)
	}

	// SkipRerank still returns bounded, ordered, unique approximate results.
	approximate := search(db.VectorSearchQuery{Limit: 5, SkipRerank: true})
	if len(approximate) != 5 {
		t.Fatalf("SkipRerank matches = %d, want 5", len(approximate))
	}
	seen := map[int64]bool{}
	for i, m := range approximate {
		if seen[m.ArticleID] {
			t.Errorf("SkipRerank returned duplicate article %d", m.ArticleID)
		}
		seen[m.ArticleID] = true
		if i > 0 && m.Similarity > approximate[i-1].Similarity {
			t.Errorf("SkipRerank results not sorted at %d: %v > %v",
				i, m.Similarity, approximate[i-1].Similarity)
		}
	}

	// Unknown model returns an empty, non-nil slice.
	unknown, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: "unknown-model", Query: query, Limit: 5,
	})
	if err != nil {
		t.Fatalf("unknown model search: %v", err)
	}
	if unknown == nil || len(unknown) != 0 {
		t.Errorf("unknown model matches = %v, want empty non-nil slice", unknown)
	}

	// Validation errors.
	for name, q := range map[string]db.VectorSearchQuery{
		"empty model": {Query: query, Limit: 5},
		"empty query": {Model: model, Limit: 5},
		"zero limit":  {Model: model, Query: query},
	} {
		if _, err := d.Vectors().SearchArticles(ctx, q); err == nil {
			t.Errorf("SearchArticles accepted %s", name)
		}
	}
}

func TestVectorIndexTracksRawSQLAndInMemoryChanges(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "raw-model"
	dims := 8
	query := make([]float32, dims)
	query[0] = 1

	base := time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, 10)
	for i := 0; i < 10; i++ {
		id := insertArticleWithEmbedding(t, ctx, d, feedID, fmt.Sprintf("raw-%d", i),
			base.Add(time.Duration(i)*time.Second), model, query)
		ids = append(ids, id)
	}

	search := func(limit int) []db.VectorMatch {
		t.Helper()
		// Negative similarities are meaningful in this test; without
		// HasMinSimilarity the search is unfiltered.
		got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
			Model: model, Query: query, Limit: limit,
		})
		if err != nil {
			t.Fatalf("SearchArticles: %v", err)
		}
		if got == nil {
			t.Fatal("SearchArticles returned nil")
		}
		return got
	}

	if got := search(12); len(got) != 10 {
		t.Fatalf("initial matches = %d, want 10", len(got))
	}
	// Equal similarities tie-break by ascending article ID.
	firstFive := search(5)
	for i := 0; i < len(firstFive); i++ {
		if firstFive[i].ArticleID != ids[i] {
			t.Errorf("tie-break match %d = %d, want %d", i, firstFive[i].ArticleID, ids[i])
		}
		if math.Abs(firstFive[i].Similarity-1) > 1e-6 {
			t.Errorf("tie-break match %d similarity = %v, want 1", i, firstFive[i].Similarity)
		}
	}

	// A raw-SQL insert (bypassing Upsert) is picked up on the next search.
	newID := insertArticleWithEmbedding(t, ctx, d, feedID, "raw-new", base.Add(time.Hour), model, query)
	got := search(12)
	if len(got) != 11 {
		t.Fatalf("matches after raw insert = %d, want 11", len(got))
	}
	found := false
	for _, m := range got {
		if m.ArticleID == newID {
			found = true
			if math.Abs(m.Similarity-1) > 1e-6 {
				t.Errorf("new article similarity = %v, want 1", m.Similarity)
			}
		}
	}
	if !found {
		t.Errorf("raw-SQL insert %d missing from search results", newID)
	}

	// A raw-SQL update is detected when created_at advances.
	neg := make([]float32, dims)
	neg[0] = -1
	future := db.FormatTime(time.Now().Add(time.Hour))
	if _, err := d.Exec(ctx, `
		UPDATE article_embeddings SET embedding = ?, created_at = ?
		WHERE article_id = ? AND model = ?`,
		db.EncodeVector(neg), future, newID, model); err != nil {
		t.Fatalf("raw update embedding: %v", err)
	}
	got = search(12)
	if len(got) != 11 {
		t.Fatalf("matches after raw update = %d, want 11", len(got))
	}
	if got[len(got)-1].ArticleID != newID {
		t.Errorf("updated article is not last: %v", got)
	}
	if math.Abs(got[len(got)-1].Similarity+1) > 1e-6 {
		t.Errorf("updated article similarity = %v, want -1", got[len(got)-1].Similarity)
	}

	// A raw-SQL delete removes the vector.
	if _, err := d.Exec(ctx, `
		DELETE FROM article_embeddings WHERE article_id = ? AND model = ?`, newID, model); err != nil {
		t.Fatalf("raw delete embedding: %v", err)
	}
	got = search(12)
	if len(got) != 10 {
		t.Fatalf("matches after raw delete = %d, want 10", len(got))
	}
	for _, m := range got {
		if m.ArticleID == newID {
			t.Errorf("deleted article %d still present in search results", newID)
		}
	}

	// Upsert refreshes a loaded bucket after a BLOB update that leaves the
	// reconciliation counters unchanged. Without it the int8 slab would keep
	// the old direction until some later database-visible change.
	if _, err := d.Exec(ctx, `
		UPDATE article_embeddings SET embedding = ?
		WHERE article_id = ? AND model = ?`,
		db.EncodeVector(neg), ids[0], model); err != nil {
		t.Fatalf("raw update without created_at: %v", err)
	}
	d.Vectors().Upsert(ids[0], model, neg, base)
	got = search(12)
	if len(got) != 10 {
		t.Fatalf("matches after in-memory upsert = %d, want 10", len(got))
	}
	if got[len(got)-1].ArticleID != ids[0] {
		t.Errorf("in-memory upsert did not move article %d to the end: %v", ids[0], got)
	}
	if math.Abs(got[len(got)-1].Similarity+1) > 1e-6 {
		t.Errorf("in-memory upsert similarity = %v, want -1", got[len(got)-1].Similarity)
	}

	// A phantom in-memory append is discarded because the database count is
	// authoritative.
	if got := queryInt64(t, ctx, d,
		`SELECT count(*) FROM article_embeddings WHERE model = ?`, model); got != 10 {
		t.Fatalf("embedding count = %d, want 10", got)
	}
	d.Vectors().Upsert(999999, model, query, base)
	got = search(12)
	if len(got) != 10 {
		t.Fatalf("matches after phantom upsert = %d, want 10", len(got))
	}
	for _, m := range got {
		if m.ArticleID == 999999 {
			t.Error("phantom Upsert article survived database reconciliation")
		}
	}

	// UpsertArticleEmbedding writes through SQLite and the index reloads it.
	if err := db.UpsertArticleEmbedding(ctx, d, ids[0], model, neg); err != nil {
		t.Fatalf("UpsertArticleEmbedding: %v", err)
	}
	got = search(12)
	if len(got) != 10 {
		t.Fatalf("matches after UpsertArticleEmbedding = %d, want 10", len(got))
	}
	if got[len(got)-1].ArticleID != ids[0] {
		t.Errorf("UpsertArticleEmbedding did not update ranking: %v", got)
	}
}

func TestWarmLoadsEveryDimension(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "multi-dims"

	vec4 := []float32{1, 0, 0, 0}
	vec8 := []float32{1, 0, 0, 0, 0, 0, 0, 0}
	base := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	id4 := insertArticleWithEmbedding(t, ctx, d, feedID, "dims-4", base, model, vec4)
	id8 := insertArticleWithEmbedding(t, ctx, d, feedID, "dims-8", base.Add(time.Second), model, vec8)

	// Upsert before any bucket is loaded is a no-op, not a panic.
	d.Vectors().Upsert(id4, model, vec4, base)

	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	got4, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: model, Query: vec4, Limit: 1,
	})
	if err != nil {
		t.Fatalf("4-dim search: %v", err)
	}
	if len(got4) != 1 || got4[0].ArticleID != id4 {
		t.Errorf("4-dim search = %v, want article %d", got4, id4)
	}

	got8, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: model, Query: vec8, Limit: 1,
	})
	if err != nil {
		t.Fatalf("8-dim search: %v", err)
	}
	if len(got8) != 1 || got8[0].ArticleID != id8 {
		t.Errorf("8-dim search = %v, want article %d", got8, id8)
	}

	if err := d.Vectors().Warm(ctx, "missing-model"); err != nil {
		t.Errorf("Warm(missing model) = %v, want nil", err)
	}
	if err := d.Vectors().Warm(ctx, ""); err == nil {
		t.Error("Warm accepted an empty model")
	}
}

func TestVectorIndexNanosecondTimeWindows(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "nano-model"
	query := []float32{1, 0, 0, 0}

	base := time.Date(2026, 11, 29, 4, 0, 0, 100, time.UTC)
	times := []time.Time{
		base,
		base.Add(1 * time.Nanosecond),
		base.Add(2 * time.Nanosecond),
	}
	ids := make([]int64, len(times))
	for i, ts := range times {
		ids[i] = insertArticleWithEmbedding(t, ctx, d, feedID, fmt.Sprintf("nano-%d", i), ts, model, query)
	}

	search := func(q db.VectorSearchQuery) []db.VectorMatch {
		t.Helper()
		q.Model = model
		q.Query = query
		q.Limit = 10
		got, err := d.Vectors().SearchArticles(ctx, q)
		if err != nil {
			t.Fatalf("SearchArticles: %v", err)
		}
		return got
	}
	assertIDs := func(label string, got []db.VectorMatch, want []int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %d matches, want %d", label, len(got), len(want))
		}
		for i := range want {
			if got[i].ArticleID != want[i] {
				t.Errorf("%s: match %d = %d, want %d", label, i, got[i].ArticleID, want[i])
			}
		}
	}

	boundary := times[1]
	assertIDs("after inclusive", search(db.VectorSearchQuery{PublishedAfter: &boundary}), []int64{ids[1], ids[2]})
	assertIDs("before inclusive", search(db.VectorSearchQuery{PublishedBefore: &boundary}), []int64{ids[0], ids[1]})
	assertIDs("before exclusive",
		search(db.VectorSearchQuery{PublishedBefore: &boundary, ExclusiveBefore: true}), []int64{ids[0]})
}

func TestVectorIndexReloadNormalizesVectors(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "normalize-model"
	base := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)

	// Vectors with the same or similar direction but wildly different norms.
	// Approximate scores must track cosine similarity, not vector magnitude.
	vectors := [][]float32{
		{3, 4},       // norm 5
		{10, 10},     // norm 14.14
		{0.01, 0.01}, // norm 0.014
		{0.02, 0},    // norm 0.02
	}
	ids := make([]int64, len(vectors))
	for i, vec := range vectors {
		ids[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("norm-%d", i), base.Add(time.Duration(i)*time.Second), model, vec)
	}

	query := []float32{1, 0}

	searchApprox := func(label string) []db.VectorMatch {
		t.Helper()
		got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
			Model: model, Query: query, Limit: len(vectors), SkipRerank: true,
		})
		if err != nil {
			t.Fatalf("%s: SearchArticles: %v", label, err)
		}
		return got
	}

	// Warm reloads raw BLOBs; quantization must normalize each vector first or
	// scores rank by vector norm instead of cosine similarity.
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	assertApproxMatchesEqual(t, "warm reload",
		searchApprox("warm reload"),
		bruteForceMatches(query, vectors, ids, len(vectors), nil), 0.01)

	// A row appended after Warm takes the incremental path and must agree with
	// the same normalized scale.
	appendedVec := []float32{0.05, 0.05}
	appendedID := insertArticleWithEmbedding(t, ctx, d, feedID, "norm-appended",
		base.Add(10*time.Second), model, appendedVec)
	vectors = append(vectors, appendedVec)
	ids = append(ids, appendedID)
	assertApproxMatchesEqual(t, "post-warm append",
		searchApprox("post-warm append"),
		bruteForceMatches(query, vectors, ids, len(vectors), nil), 0.01)
}

func TestVectorIndexMinSimilarityGate(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "gate-model"
	base := time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)

	vectors := [][]float32{
		{1, 0},  // cosine 1
		{1, 1},  // cosine 0.7071
		{0, 1},  // cosine 0
		{-1, 0}, // cosine -1
	}
	ids := make([]int64, len(vectors))
	for i, vec := range vectors {
		ids[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("gate-%d", i), base.Add(time.Duration(i)*time.Second), model, vec)
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	search := func(q db.VectorSearchQuery) []db.VectorMatch {
		t.Helper()
		q.Model = model
		q.Query = []float32{1, 0}
		q.Limit = 10
		got, err := d.Vectors().SearchArticles(ctx, q)
		if err != nil {
			t.Fatalf("SearchArticles(%+v): %v", q, err)
		}
		return got
	}
	assertIDs := func(label string, got []db.VectorMatch, want ...int64) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: got %d matches, want %d (%v)", label, len(got), len(want), got)
		}
		for i := range want {
			if got[i].ArticleID != want[i] {
				t.Errorf("%s: match %d = %d, want %d", label, i, got[i].ArticleID, want[i])
			}
		}
	}

	// Without HasMinSimilarity the top-K is unfiltered and keeps negative
	// cosine matches.
	assertIDs("unfiltered rerank", search(db.VectorSearchQuery{}), ids[0], ids[1], ids[2], ids[3])
	assertIDs("unfiltered skip rerank", search(db.VectorSearchQuery{SkipRerank: true}), ids[0], ids[1], ids[2], ids[3])

	// MinSimilarity alone is ignored.
	assertIDs("ignored threshold", search(db.VectorSearchQuery{MinSimilarity: 0.5}), ids[0], ids[1], ids[2], ids[3])

	// The floor applies only when HasMinSimilarity is set.
	assertIDs("rerank floor", search(db.VectorSearchQuery{HasMinSimilarity: true, MinSimilarity: 0.5}), ids[0], ids[1])
	assertIDs("skip rerank floor",
		search(db.VectorSearchQuery{HasMinSimilarity: true, MinSimilarity: 0.5, SkipRerank: true}), ids[0], ids[1])

	unfiltered := search(db.VectorSearchQuery{})
	if sim := unfiltered[len(unfiltered)-1].Similarity; math.Abs(sim+1) > 1e-6 {
		t.Errorf("negative match similarity = %v, want -1", sim)
	}
}

func TestVectorIndexHandlesZeroAndNonFiniteVectors(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "degenerate-model"
	query := []float32{1, 0}
	base := time.Date(2026, 11, 29, 2, 0, 0, 0, time.UTC)

	good := [][]float32{{1, 0}, {0, 1}, {-1, 0}}
	goodIDs := make([]int64, len(good))
	for i, vec := range good {
		goodIDs[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("good-%d", i), base.Add(time.Duration(i)*time.Second), model, vec)
	}

	// Degenerate rows written by raw SQL before the bucket is loaded.
	zeroID := insertArticleWithEmbedding(t, ctx, d, feedID, "zero-before",
		base.Add(3*time.Second), model, []float32{0, 0})
	nanID := insertArticleWithEmbedding(t, ctx, d, feedID, "nan-before",
		base.Add(4*time.Second), model, []float32{float32(math.NaN()), 0})

	search := func(label string, skipRerank bool) []db.VectorMatch {
		t.Helper()
		got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
			Model: model, Query: query, Limit: 10, SkipRerank: skipRerank,
		})
		if err != nil {
			t.Fatalf("%s: SearchArticles: %v", label, err)
		}
		return got
	}
	check := func(label string, got []db.VectorMatch, degenerate ...int64) {
		t.Helper()
		if want := len(goodIDs) + len(degenerate); len(got) != want {
			t.Fatalf("%s: got %d matches, want %d (%v)", label, len(got), want, got)
		}
		byID := make(map[int64]float64, len(got))
		for _, m := range got {
			byID[m.ArticleID] = m.Similarity
		}
		for _, id := range goodIDs {
			if _, ok := byID[id]; !ok {
				t.Errorf("%s: article %d missing from results", label, id)
			}
		}
		for _, id := range degenerate {
			sim, ok := byID[id]
			if !ok {
				t.Errorf("%s: degenerate article %d missing from results", label, id)
				continue
			}
			if math.Abs(sim) > 1e-6 {
				t.Errorf("%s: degenerate article %d similarity = %v, want 0", label, id, sim)
			}
		}
		if sim := byID[goodIDs[0]]; math.Abs(sim-1) > 1e-6 {
			t.Errorf("%s: article %d similarity = %v, want 1", label, goodIDs[0], sim)
		}
	}

	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}
	// The old zero-length append left len(b.data) short of len(b.ids)*dims, so
	// the first scan panicked. Repeated scans prove the slab stays aligned.
	for i := 0; i < 3; i++ {
		check(fmt.Sprintf("warm scan %d", i), search("warm scan", true), zeroID, nanID)
	}
	// The exact rerank path also touches the degenerate rows.
	_ = search("warm rerank", false)

	// Degenerate rows appended by raw SQL after the bucket is warm.
	zeroAfterID := insertArticleWithEmbedding(t, ctx, d, feedID, "zero-after",
		base.Add(5*time.Second), model, []float32{0, 0})
	nanAfterID := insertArticleWithEmbedding(t, ctx, d, feedID, "inf-after",
		base.Add(6*time.Second), model, []float32{float32(math.Inf(1)), 0})
	check("raw append", search("raw append", true), zeroID, nanID, zeroAfterID, nanAfterID)

	// In-memory Upsert of degenerate vectors must not corrupt the bucket.
	d.Vectors().Upsert(goodIDs[1], model, []float32{0, 0}, base)
	d.Vectors().Upsert(goodIDs[2], model, []float32{float32(math.NaN()), 0}, base)
	got := search("after degenerate upsert", true)
	check("after degenerate upsert", got, zeroID, nanID, zeroAfterID, nanAfterID)
	if sim := got[0].Similarity; math.Abs(sim-1) > 1e-6 {
		t.Errorf("top similarity after degenerate upsert = %v, want 1", sim)
	}
	_ = search("after degenerate upsert rerank", false)
}

func TestVectorIndexConcurrentUpsertAndSearch(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "concurrent-model"
	const dims = 16
	base := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)

	const seeded = 12
	seedIDs := make([]int64, seeded)
	for i := 0; i < seeded; i++ {
		vec := make([]float32, dims)
		vec[i%dims] = 1
		seedIDs[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("concurrent-seed-%d", i), base.Add(time.Duration(i)*time.Second), model, vec)
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	const (
		writers     = 3
		perWriter   = 10
		upserters   = 2
		perUpserter = 15
		searchers   = 4
		perSearcher = 20
	)
	var wg sync.WaitGroup
	errCh := make(chan error, writers+upserters+searchers)

	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWriter; i++ {
				guid := fmt.Sprintf("concurrent-w%d-%d", w, i)
				vec := make([]float32, dims)
				vec[(w+i)%dims] = 1
				var articleID int64
				if err := d.WriteQueryRow(ctx, `
					INSERT INTO articles (feed_id, guid, url, title, published_at)
					VALUES (?, ?, ?, ?, ?) RETURNING id`,
					feedID, guid, "https://example.com/articles/"+guid, guid,
					db.FormatTime(base.Add(time.Duration(w*perWriter+i)*time.Second))).Scan(&articleID); err != nil {
					errCh <- fmt.Errorf("writer %d insert %d: %w", w, i, err)
					return
				}
				if err := db.UpsertArticleEmbedding(ctx, d, articleID, model, vec); err != nil {
					errCh <- fmt.Errorf("writer %d embedding %d: %w", w, i, err)
					return
				}
			}
		}(w)
	}

	for u := 0; u < upserters; u++ {
		wg.Add(1)
		go func(u int) {
			defer wg.Done()
			for i := 0; i < perUpserter; i++ {
				id := seedIDs[(u+i)%len(seedIDs)]
				vec := make([]float32, dims)
				vec[(u*7+i)%dims] = 1
				if err := db.UpsertArticleEmbedding(ctx, d, id, model, vec); err != nil {
					errCh <- fmt.Errorf("upserter %d write %d: %w", u, i, err)
					return
				}
				d.Vectors().Upsert(id, model, vec, base)
			}
		}(u)
	}

	for s := 0; s < searchers; s++ {
		wg.Add(1)
		go func(s int) {
			defer wg.Done()
			query := make([]float32, dims)
			query[s%dims] = 1
			for i := 0; i < perSearcher; i++ {
				got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
					Model: model, Query: query, Limit: 5, SkipRerank: i%2 == 1,
				})
				if err != nil {
					errCh <- fmt.Errorf("searcher %d query %d: %w", s, i, err)
					return
				}
				if len(got) > 5 {
					errCh <- fmt.Errorf("searcher %d query %d returned %d matches", s, i, len(got))
					return
				}
				for j := 1; j < len(got); j++ {
					if got[j].Similarity > got[j-1].Similarity {
						errCh <- fmt.Errorf("searcher %d query %d results not sorted: %v", s, i, got)
						return
					}
				}
			}
		}(s)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent vector index error: %v", err)
	}

	wantArticles := int64(seeded + writers*perWriter)
	if got := queryInt64(t, ctx, d, `SELECT count(*) FROM articles`); got != wantArticles {
		t.Errorf("article count = %d, want %d", got, wantArticles)
	}
	if got := queryInt64(t, ctx, d, `SELECT count(*) FROM article_embeddings WHERE model = ?`, model); got != wantArticles {
		t.Errorf("embedding count = %d, want %d", got, wantArticles)
	}
	query := make([]float32, dims)
	query[0] = 1
	got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: model, Query: query, Limit: 5,
	})
	if err != nil {
		t.Fatalf("final search: %v", err)
	}
	if len(got) != 5 {
		t.Errorf("final search matches = %d, want 5", len(got))
	}
}

// TestVectorIndexDetectsInPlaceUpdateWithoutAdvancingMaxCreatedAt is the
// Round 2 reproduction: an in-place UPDATE keeps MAX(rowid) and can move
// created_at backwards, so neither of the old reconciliation counters moves.
// Only the trigger-maintained update_gen reveals the change.
func TestVectorIndexDetectsInPlaceUpdateWithoutAdvancingMaxCreatedAt(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "inplace-update-model"
	base := time.Date(2026, 11, 29, 5, 0, 0, 0, time.UTC)

	original := []float32{1, 0, 0, 0}
	updated := []float32{-1, 0, 0, 0}
	ids := make([]int64, 3)
	for i := range ids {
		ids[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("inplace-%d", i), base.Add(time.Duration(i)*time.Second), model, original)
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	search := func(label string, skipRerank bool) []db.VectorMatch {
		t.Helper()
		got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
			Model: model, Query: original, Limit: 10, SkipRerank: skipRerank,
		})
		if err != nil {
			t.Fatalf("%s: SearchArticles: %v", label, err)
		}
		if got == nil {
			t.Fatalf("%s: SearchArticles returned nil", label)
		}
		return got
	}

	before := search("before update", true)
	if len(before) != len(ids) {
		t.Fatalf("matches before update = %d, want %d", len(before), len(ids))
	}

	// The updated created_at is older than article 3's, so MAX(created_at)
	// does not advance. The rowid is unchanged, so MAX(rowid) does not move
	// either, and the row count is stable.
	if _, err := d.Exec(ctx, `
		UPDATE article_embeddings SET embedding = ?, created_at = ?
		WHERE article_id = ? AND model = ?`,
		db.EncodeVector(updated), db.FormatTime(base), ids[1], model); err != nil {
		t.Fatalf("in-place update embedding: %v", err)
	}

	got := search("after in-place update", true)
	if len(got) != len(ids) {
		t.Fatalf("matches after in-place update = %d, want %d (%v)", len(got), len(ids), got)
	}
	last := got[len(got)-1]
	if last.ArticleID != ids[1] {
		t.Errorf("updated article is not last: %v", got)
	}
	if sim := last.Similarity; math.Abs(sim+1) > 1e-6 {
		t.Errorf("updated article similarity = %v, want -1", sim)
	}

	// The exact rerank path reads SQLite directly, so it agrees once the
	// candidate set comes from a refreshed bucket.
	exact := search("after in-place update rerank", false)
	for _, m := range exact {
		if m.ArticleID == ids[1] && math.Abs(m.Similarity+1) > 1e-6 {
			t.Errorf("reranked similarity = %v, want -1", m.Similarity)
		}
	}
}

// TestVectorIndexDetectsSimultaneousUpdateAndInsert is the Round 2
// reproduction where an UPDATE lands in an existing row and an INSERT bumps
// MAX(rowid) at the same time. An append-only reconciliation would pick up the
// new row but silently keep the old vector for the updated one.
func TestVectorIndexDetectsSimultaneousUpdateAndInsert(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "update-and-insert-model"
	base := time.Date(2026, 11, 29, 6, 0, 0, 0, time.UTC)

	original := []float32{1, 0, 0, 0}
	updated := []float32{-1, 0, 0, 0}
	orthogonal := []float32{0, 1, 0, 0}
	ids := make([]int64, 3)
	for i := range ids {
		ids[i] = insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("update-insert-%d", i), base.Add(time.Duration(i)*time.Second), model, original)
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	// Update one existing row in place with an older created_at, then insert a
	// brand-new row so MAX(rowid) advances in the same reconciliation window.
	if _, err := d.Exec(ctx, `
		UPDATE article_embeddings SET embedding = ?, created_at = ?
		WHERE article_id = ? AND model = ?`,
		db.EncodeVector(updated), db.FormatTime(base), ids[1], model); err != nil {
		t.Fatalf("in-place update embedding: %v", err)
	}
	newID := insertArticleWithEmbedding(t, ctx, d, feedID, "update-insert-new",
		base.Add(10*time.Second), model, orthogonal)

	got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: model, Query: original, Limit: 10, SkipRerank: true,
	})
	if err != nil {
		t.Fatalf("SearchArticles: %v", err)
	}
	if len(got) != len(ids)+1 {
		t.Fatalf("matches after update+insert = %d, want %d (%v)", len(got), len(ids)+1, got)
	}

	byID := make(map[int64]float64, len(got))
	for _, m := range got {
		byID[m.ArticleID] = m.Similarity
	}
	if sim, ok := byID[newID]; !ok {
		t.Errorf("inserted article %d missing from results", newID)
	} else if math.Abs(sim) > 1e-6 {
		t.Errorf("inserted article similarity = %v, want 0", sim)
	}
	if sim, ok := byID[ids[1]]; !ok {
		t.Errorf("updated article %d missing from results", ids[1])
	} else if math.Abs(sim+1) > 1e-6 {
		t.Errorf("updated article similarity = %v, want -1", sim)
	}
}

func TestCosineSimilarityRejectsNonFiniteValues(t *testing.T) {
	nan := float32(math.NaN())
	inf := float32(math.Inf(1))
	cases := []struct {
		name string
		a, b []float32
	}{
		{"NaN in a", []float32{nan, 1}, []float32{1, 1}},
		{"NaN in b", []float32{1, 1}, []float32{1, nan}},
		{"+Inf in a", []float32{inf, 1}, []float32{1, 1}},
		{"-Inf in b", []float32{1, 1}, []float32{-inf, 1}},
		{"NaN and Inf together", []float32{nan}, []float32{inf}},
	}
	for _, tc := range cases {
		got := db.CosineSimilarity(tc.a, tc.b)
		if math.IsNaN(got) || math.IsInf(got, 0) || got != 0 {
			t.Errorf("%s: CosineSimilarity = %v, want 0", tc.name, got)
		}
	}
}

func TestNormalizeVectorAndDotProductEdgeCasesAndAccuracy(t *testing.T) {
	nan := float32(math.NaN())
	posInf := float32(math.Inf(1))
	negInf := float32(math.Inf(-1))

	for _, tc := range []struct {
		name string
		vec  []float32
	}{
		{"nil", nil},
		{"empty", []float32{}},
		{"zero", []float32{0, 0, 0}},
		{"NaN", []float32{1, nan, 2}},
		{"+Inf", []float32{1, posInf, 2}},
		{"-Inf", []float32{1, negInf, 2}},
	} {
		if got := db.NormalizeVector(tc.vec); got != nil {
			t.Errorf("NormalizeVector(%s) = %v, want nil", tc.name, got)
		}
	}

	for _, tc := range []struct {
		name string
		a, b []float32
	}{
		{"both nil", nil, nil},
		{"both empty", []float32{}, []float32{}},
		{"mismatched length", []float32{1, 2}, []float32{1, 2, 3}},
		{"zero vector", []float32{0, 0}, []float32{1, 2}},
		{"NaN in a", []float32{nan, 1}, []float32{1, 1}},
		{"NaN in b", []float32{1, 1}, []float32{1, nan}},
		{"+Inf in a", []float32{posInf, 1}, []float32{1, 1}},
		{"-Inf in b", []float32{1, 1}, []float32{negInf, 1}},
		{"NaN times zero", []float32{nan, 1}, []float32{0, 1}},
		{"Inf times zero", []float32{posInf, 1}, []float32{0, 1}},
		{"Inf minus Inf", []float32{posInf, negInf}, []float32{1, 1}},
		{"float32 overflow", []float32{math.MaxFloat32}, []float32{math.MaxFloat32}},
	} {
		got := db.DotProduct(tc.a, tc.b)
		if math.IsNaN(got) || math.IsInf(got, 0) || got != 0 {
			t.Errorf("DotProduct(%s) = %v, want 0", tc.name, got)
		}
	}

	rng := rand.New(rand.NewSource(99))
	const dims = 1024
	for trial := 0; trial < 50; trial++ {
		scaleA := math.Pow(10, rng.Float64()*4-2)
		scaleB := math.Pow(10, rng.Float64()*4-2)
		a := make([]float32, dims)
		b := make([]float32, dims)
		for i := 0; i < dims; i++ {
			a[i] = float32(rng.NormFloat64() * scaleA)
			b[i] = float32(rng.NormFloat64() * scaleB)
		}
		want := db.CosineSimilarity(a, b)
		got := db.DotProduct(db.NormalizeVector(a), db.NormalizeVector(b))
		if diff := math.Abs(got - want); diff > 1e-6 {
			t.Errorf("trial %d: normalized DotProduct = %.9f, CosineSimilarity = %.9f (diff %.9e > 1e-6)",
				trial, got, want, diff)
		}
	}
}

func TestVectorIndexDegenerateQueryNeverReturnsNaN(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "degenerate-query-model"
	base := time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)

	vectors := [][]float32{{1, 0}, {0, 1}}
	for i, vec := range vectors {
		insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("query-%d", i), base.Add(time.Duration(i)*time.Second), model, vec)
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	queries := map[string][]float32{
		"zero": {0, 0},
		"NaN":  {float32(math.NaN()), 1},
		"Inf":  {float32(math.Inf(1)), 1},
	}
	for name, query := range queries {
		for _, skipRerank := range []bool{false, true} {
			got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
				Model: model, Query: query, Limit: 10, SkipRerank: skipRerank,
			})
			if err != nil {
				t.Fatalf("%s query (skip rerank %v): SearchArticles: %v", name, skipRerank, err)
			}
			if got == nil {
				t.Fatalf("%s query (skip rerank %v): SearchArticles returned nil", name, skipRerank)
			}
			for _, m := range got {
				if math.IsNaN(m.Similarity) || math.IsInf(m.Similarity, 0) {
					t.Errorf("%s query (skip rerank %v): similarity for article %d = %v",
						name, skipRerank, m.ArticleID, m.Similarity)
				}
			}
			// A query with no direction cannot rank anything.
			if len(got) != 0 {
				t.Errorf("%s query (skip rerank %v) returned %d matches, want 0", name, skipRerank, len(got))
			}
		}
	}
}

func TestVectorIndexReloadLoadedReconcilesPrunedBuckets(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()

	d := db.NewTestDB(t)
	feedID := insertFeed(t, ctx, d, "https://example.com/feed.xml", "Example")
	model := "reload-loaded-model"
	base := time.Date(2026, 11, 29, 7, 0, 0, 0, time.UTC)

	ids := make([]int64, 0, 2)
	for i, vec := range [][]float32{{1, 0}, {0, 1}} {
		ids = append(ids, insertArticleWithEmbedding(t, ctx, d, feedID,
			fmt.Sprintf("reload-%d", i), base.Add(time.Duration(i)*time.Second), model, vec))
	}
	if err := d.Vectors().Warm(ctx, model); err != nil {
		t.Fatalf("Warm: %v", err)
	}

	// Delete every embedding directly, mimicking a retention prune that takes
	// the bucket down to zero rows.
	if _, err := d.Exec(ctx, `DELETE FROM article_embeddings WHERE model = ?`, model); err != nil {
		t.Fatalf("delete embeddings: %v", err)
	}
	if err := d.Vectors().ReloadLoaded(ctx); err != nil {
		t.Fatalf("ReloadLoaded: %v", err)
	}

	got, err := d.Vectors().SearchArticles(ctx, db.VectorSearchQuery{
		Model: model, Query: []float32{1, 0}, Limit: 10,
	})
	if err != nil {
		t.Fatalf("SearchArticles: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("SearchArticles after pruning to zero = %v, want no matches", got)
	}

	var rowCount int64
	if err := d.QueryRow(ctx, `
		SELECT COALESCE((SELECT row_count FROM article_embedding_stats WHERE model = ?), 0)`,
		model).Scan(&rowCount); err != nil {
		t.Fatalf("query embedding stats: %v", err)
	}
	if rowCount != 0 {
		t.Fatalf("article_embedding_stats.row_count = %d, want 0", rowCount)
	}
	_ = ids
}

func TestVectorIndexReloadLoadedWithNoLoadedBuckets(t *testing.T) {
	ctx, cancel := testContext(t)
	defer cancel()
	d := db.NewTestDB(t)
	if err := d.Vectors().ReloadLoaded(ctx); err != nil {
		t.Fatalf("ReloadLoaded on fresh index: %v", err)
	}
}
