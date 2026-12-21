package db

import (
	"container/heap"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"runtime"
	"sort"
	"sync"
	"time"
)

// EncodeVector renders vec as little-endian IEEE 754 float32 bytes. An empty
// vector encodes as nil.
func EncodeVector(vec []float32) []byte {
	if len(vec) == 0 {
		return nil
	}
	buf := make([]byte, 4*len(vec))
	for i, f := range vec {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

// DecodeVector parses a little-endian float32 BLOB. An empty BLOB decodes as
// nil; malformed lengths are errors.
func DecodeVector(blob []byte) ([]float32, error) {
	if len(blob) == 0 {
		return nil, nil
	}
	if len(blob)%4 != 0 {
		return nil, fmt.Errorf("decode vector: blob length %d is not a multiple of 4", len(blob))
	}
	out := make([]float32, len(blob)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return out, nil
}

// CosineSimilarity returns the cosine similarity of a and b. It returns 0 for
// mismatched or empty vectors, for zero norms, and whenever the computation
// would be NaN or infinite (NaN/Inf inputs or norms).
func CosineSimilarity(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		x := float64(a[i])
		y := float64(b[i])
		if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
			return 0
		}
		dot += x * y
		normA += x * x
		normB += y * y
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	sim := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if math.IsNaN(sim) || math.IsInf(sim, 0) {
		return 0
	}
	return sim
}

// DotProduct returns the dot product of a and b using float32 accumulation.
// It returns 0 for empty or mismatched vectors and whenever the result is NaN
// or infinite. Callers that want cosine similarity should normalize both
// vectors once with NormalizeVector.
func DotProduct(a, b []float32) float64 {
	n := len(a)
	if n == 0 || n != len(b) {
		return 0
	}
	_ = b[n-1]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i <= n-4; i += 4 {
		x := a[i : i+4 : i+4]
		y := b[i : i+4 : i+4]
		s0 += x[0] * y[0]
		s1 += x[1] * y[1]
		s2 += x[2] * y[2]
		s3 += x[3] * y[3]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	res := float64(sum)
	if math.IsNaN(res) || math.IsInf(res, 0) {
		return 0
	}
	return res
}

// NormalizeVector returns an L2-normalized copy of vec. Empty vectors,
// zero-norm vectors, and vectors containing NaN or Inf return nil.
func NormalizeVector(vec []float32) []float32 {
	if len(vec) == 0 {
		return nil
	}
	var sum float64
	for _, f := range vec {
		x := float64(f)
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil
		}
		sum += x * x
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil
	}
	out := make([]float32, len(vec))
	for i, f := range vec {
		out[i] = float32(float64(f) / norm)
	}
	return out
}

// UpsertArticleEmbedding inserts or replaces one article's embedding for
// model. created_at is refreshed so the vector index notices the update.
func UpsertArticleEmbedding(ctx context.Context, exec Execer, articleID int64, model string, vec []float32) error {
	if len(vec) == 0 {
		return errors.New("upsert article embedding: empty vector")
	}
	_, err := exec.Exec(ctx, `
		INSERT INTO article_embeddings (article_id, model, dims, embedding, created_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (article_id, model) DO UPDATE SET
			dims = excluded.dims,
			embedding = excluded.embedding,
			created_at = excluded.created_at`,
		articleID, model, len(vec), EncodeVector(vec), Now())
	if err != nil {
		return fmt.Errorf("upsert article embedding: %w", err)
	}
	return nil
}

// VectorSearchQuery describes a nearest-neighbour search. The zero value
// reranks candidates with exact float32 data; set SkipRerank to avoid the
// extra SQL round trip.
type VectorSearchQuery struct {
	Model string
	Query []float32
	Limit int
	// MinSimilarity is a cosine-similarity floor. It is ignored unless
	// HasMinSimilarity is true.
	MinSimilarity float64
	// HasMinSimilarity enables the MinSimilarity floor. When false, the search
	// returns the unfiltered top-K and negative similarities are kept.
	HasMinSimilarity bool
	PublishedAfter   *time.Time // inclusive: published_at >= PublishedAfter
	PublishedBefore  *time.Time // inclusive unless ExclusiveBefore is true
	ExclusiveBefore  bool
	ExcludeIDs       map[int64]struct{}
	SkipRerank       bool
}

// VectorMatch is one search result.
type VectorMatch struct {
	ArticleID  int64
	Similarity float64
}

type bucketKey struct {
	model string
	dims  int
}

// VectorIndex keeps every loaded (model, dims) bucket in memory as a
// contiguous int8 slab. Search scans the slab, keeps a bounded candidate set,
// then reranks those candidates against the exact float32 BLOBs in SQLite.
type VectorIndex struct {
	mu       sync.RWMutex
	reloadMu sync.Mutex
	db       *DB
	buckets  map[bucketKey]*vectorBucket
}

type vectorBucket struct {
	dims            int
	ids             []int64
	publishedNano   []int64
	scales          []float32
	data            []int8
	slotByID        map[int64]int
	loadedCount     int64
	loadedMaxRowID  int64
	loadedUpdateGen int64
	upsertGen       uint64
	loaded          bool
}

func newVectorIndex(d *DB) *VectorIndex {
	return &VectorIndex{
		db:      d,
		buckets: make(map[bucketKey]*vectorBucket),
	}
}

func newVectorBucket(dims int) *vectorBucket {
	return &vectorBucket{
		dims:     dims,
		slotByID: make(map[int64]int),
	}
}

// Warm loads every (model, dims) bucket for model.
func (v *VectorIndex) Warm(ctx context.Context, model string) error {
	if model == "" {
		return errors.New("warm vector index: empty model")
	}
	rows, err := v.db.Query(ctx,
		`SELECT DISTINCT dims FROM article_embeddings WHERE model = ? ORDER BY dims`, model)
	if err != nil {
		return fmt.Errorf("warm vector index: list dims: %w", err)
	}
	var dimsList []int
	for rows.Next() {
		var dims int
		if err := rows.Scan(&dims); err != nil {
			rows.Close()
			return fmt.Errorf("warm vector index: scan dims: %w", err)
		}
		dimsList = append(dimsList, dims)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("warm vector index: iterate dims: %w", err)
	}
	rows.Close()

	for _, dims := range dimsList {
		if _, err := v.syncBucket(ctx, model, dims); err != nil {
			return err
		}
	}
	return nil
}

// ReloadLoaded reconciles every bucket already present in memory with the
// current article_embeddings counters. Warm only discovers buckets that still
// have rows, so a bucket pruned down to zero rows needs this to release its
// slab and match the empty database state.
func (v *VectorIndex) ReloadLoaded(ctx context.Context) error {
	v.mu.RLock()
	keys := make([]bucketKey, 0, len(v.buckets))
	for key := range v.buckets {
		keys = append(keys, key)
	}
	v.mu.RUnlock()

	sort.Slice(keys, func(i, j int) bool {
		if keys[i].model != keys[j].model {
			return keys[i].model < keys[j].model
		}
		return keys[i].dims < keys[j].dims
	})
	for _, key := range keys {
		if _, err := v.syncBucket(ctx, key.model, key.dims); err != nil {
			return err
		}
	}
	return nil
}

// Upsert updates or appends a loaded bucket in place. It does not bypass the
// database reconciliation performed by SearchArticles, so database truth
// still wins when a stale bucket is detected. upsertGen lets a concurrent
// reload notice that it is about to replace a bucket this call changed.
func (v *VectorIndex) Upsert(articleID int64, model string, vec []float32, publishedAt time.Time) {
	if len(vec) == 0 {
		return
	}
	key := bucketKey{model: model, dims: len(vec)}

	v.mu.Lock()
	defer v.mu.Unlock()

	b := v.buckets[key]
	if b == nil {
		return
	}
	b.upsertGen++
	if !b.loaded {
		return
	}
	if b.set(articleID, vec, publishedAt) {
		// The caller inserted the row before upserting. Keeping loadedCount in
		// step lets the next reconciliation load that row's rowid instead of
		// deciding a delete happened.
		b.loadedCount++
	}
}

// SearchArticles returns up to q.Limit matches ordered by descending exact
// similarity (ties by ascending article ID). The result is always non-nil.
func (v *VectorIndex) SearchArticles(ctx context.Context, q VectorSearchQuery) ([]VectorMatch, error) {
	if q.Model == "" {
		return nil, errors.New("vector search: empty model")
	}
	if len(q.Query) == 0 {
		return nil, errors.New("vector search: empty query vector")
	}
	if q.Limit <= 0 {
		return nil, errors.New("vector search: limit must be positive")
	}
	// A zero, NaN, or Inf query has no direction. Ranking against it would
	// produce NaN similarities, so return no matches instead.
	if NormalizeVector(q.Query) == nil {
		return []VectorMatch{}, nil
	}

	b, err := v.syncBucket(ctx, q.Model, len(q.Query))
	if err != nil {
		return nil, err
	}

	queryQuantized, queryScale := quantizeVector(q.Query)

	minApprox := math.Inf(-1)
	if q.HasMinSimilarity {
		minApprox = q.MinSimilarity - 0.04
	}
	filter := vectorFilter{
		exclude:   q.ExcludeIDs,
		minApprox: minApprox,
	}
	if q.PublishedAfter != nil {
		nano := q.PublishedAfter.UnixNano()
		filter.afterNano = &nano
	}
	if q.PublishedBefore != nil {
		nano := q.PublishedBefore.UnixNano()
		filter.beforeNano = &nano
		filter.beforeInclusive = !q.ExclusiveBefore
	}

	v.mu.RLock()
	if len(b.ids) == 0 {
		v.mu.RUnlock()
		return []VectorMatch{}, nil
	}
	candidateLimit := q.Limit * 4
	if candidateLimit < 160 {
		candidateLimit = 160
	}
	if candidateLimit > len(b.ids) {
		candidateLimit = len(b.ids)
	}
	candidates := scanBucket(b, queryQuantized, queryScale, filter, candidateLimit)
	v.mu.RUnlock()

	if len(candidates) == 0 {
		return []VectorMatch{}, nil
	}

	if q.SkipRerank {
		matches := make([]VectorMatch, 0, len(candidates))
		for _, c := range candidates {
			if q.HasMinSimilarity && c.sim < q.MinSimilarity {
				continue
			}
			matches = append(matches, VectorMatch{ArticleID: c.id, Similarity: c.sim})
		}
		sortMatches(matches)
		if len(matches) > q.Limit {
			matches = matches[:q.Limit]
		}
		return matches, nil
	}

	return v.rerankExact(ctx, q, candidates)
}

// bucketStats reads the trigger-maintained counters for one (model, dims)
// bucket with a single primary-key lookup. A bucket that has never held a row
// reads as all zeroes.
func (v *VectorIndex) bucketStats(ctx context.Context, model string, dims int) (count, maxRowID, updateGen int64, err error) {
	err = v.db.QueryRow(ctx, `
		SELECT row_count, max_rowid, update_gen
		FROM article_embedding_stats
		WHERE model = ? AND dims = ?`, model, dims).
		Scan(&count, &maxRowID, &updateGen)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, nil
	}
	if err != nil {
		return 0, 0, 0, fmt.Errorf("vector index: inspect %s/%d: %w", model, dims, err)
	}
	return count, maxRowID, updateGen, nil
}

// syncBucket reconciles one bucket with article_embeddings. Full reloads read
// SQLite and build a fresh bucket outside v.mu; the index lock is only held
// for the final pointer swap and for applying incrementally fetched rows.
// update_gen catches in-place updates that leave row counts and rowids
// unchanged.
func (v *VectorIndex) syncBucket(ctx context.Context, model string, dims int) (*vectorBucket, error) {
	key := bucketKey{model: model, dims: dims}

	v.mu.Lock()
	if v.buckets[key] == nil {
		v.buckets[key] = newVectorBucket(dims)
	}
	v.mu.Unlock()

	dbCount, dbMaxRowID, dbUpdateGen, err := v.bucketStats(ctx, model, dims)
	if err != nil {
		return nil, err
	}

	v.mu.Lock()
	b := v.buckets[key]
	if b == nil || !b.loaded || dbUpdateGen != b.loadedUpdateGen || dbCount < b.loadedCount {
		v.mu.Unlock()
		return v.reloadBucket(ctx, key, model)
	}
	if dbMaxRowID <= b.loadedMaxRowID {
		if dbCount != b.loadedCount || dbMaxRowID != b.loadedMaxRowID {
			v.mu.Unlock()
			return v.reloadBucket(ctx, key, model)
		}
		v.mu.Unlock()
		return b, nil
	}
	afterRowID := b.loadedMaxRowID
	v.mu.Unlock()

	// Fetch appended rows before taking the index lock so a large insert batch
	// never blocks searches on every bucket.
	rows, err := v.fetchRowsAfter(ctx, model, dims, afterRowID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return v.reloadBucket(ctx, key, model)
	}

	v.mu.Lock()
	b = v.buckets[key]
	if b == nil || !b.loaded || b.loadedMaxRowID != afterRowID || b.loadedUpdateGen != dbUpdateGen {
		v.mu.Unlock()
		return v.reloadBucket(ctx, key, model)
	}
	for _, row := range rows {
		b.setQuantized(row.articleID, row.values, row.scale, row.publishedNano)
	}
	// The bucket must end up holding exactly the rows the counters describe.
	// A concurrent in-memory Upsert or a missed delete forces a reload instead
	// of leaving the slab out of step with the database.
	if int64(len(b.ids)) != dbCount {
		v.mu.Unlock()
		return v.reloadBucket(ctx, key, model)
	}
	b.loadedCount = dbCount
	b.loadedMaxRowID = dbMaxRowID
	b.loadedUpdateGen = dbUpdateGen
	b.loaded = true
	v.mu.Unlock()
	return b, nil
}

// reloadBucket builds and publishes a complete replacement for one bucket.
// The SQLite read and slab construction happen outside v.mu, so searches on
// other buckets and already-loaded data continue while a reload runs.
// reloadMu serializes reloads so concurrent callers do not repeat the same
// work; a caller that waited reuses a bucket another caller already swapped in.
func (v *VectorIndex) reloadBucket(ctx context.Context, key bucketKey, model string) (*vectorBucket, error) {
	v.reloadMu.Lock()
	defer v.reloadMu.Unlock()

	dbCount, dbMaxRowID, dbUpdateGen, err := v.bucketStats(ctx, model, key.dims)
	if err != nil {
		return nil, err
	}

	// Another caller may have reloaded this bucket while we waited for
	// reloadMu. Reuse its work when the database has not moved since.
	v.mu.RLock()
	current := v.buckets[key]
	if current != nil && current.loaded &&
		current.loadedCount == dbCount && current.loadedMaxRowID == dbMaxRowID &&
		current.loadedUpdateGen == dbUpdateGen {
		v.mu.RUnlock()
		return current, nil
	}
	var prevUpsertGen uint64
	if current != nil {
		prevUpsertGen = current.upsertGen
	}
	v.mu.RUnlock()

	fresh, err := v.loadBucket(ctx, model, key.dims, dbCount)
	if err != nil {
		return nil, err
	}
	fresh.loadedCount = dbCount
	fresh.loadedMaxRowID = dbMaxRowID
	fresh.loadedUpdateGen = dbUpdateGen
	fresh.loaded = true

	v.mu.Lock()
	// An in-memory Upsert applied to the bucket being replaced while the load
	// ran. Mark the replacement stale so the next access re-reads database
	// truth, which cannot lose the upsert permanently.
	if current := v.buckets[key]; current != nil && current.upsertGen != prevUpsertGen {
		fresh.loadedUpdateGen = -1
	}
	v.buckets[key] = fresh
	v.mu.Unlock()
	return fresh, nil
}

// loadBucket reads every embedding for model/dims into a new bucket. The
// bucket is not visible to searches until reloadBucket publishes it. expected
// is the trigger-maintained row count used to size the slab up front.
func (v *VectorIndex) loadBucket(ctx context.Context, model string, dims int, expected int64) (*vectorBucket, error) {
	rows, err := v.db.Query(ctx, `
		SELECT e.article_id, a.published_at, e.embedding
		FROM article_embeddings e
		JOIN articles a ON a.id = e.article_id
		WHERE e.model = ? AND e.dims = ?
		ORDER BY e.rowid`,
		model, dims)
	if err != nil {
		return nil, fmt.Errorf("vector index: load %s/%d: %w", model, dims, err)
	}
	defer rows.Close()

	b := newVectorBucket(dims)
	if expected > 0 {
		b.ids = make([]int64, 0, int(expected))
		b.publishedNano = make([]int64, 0, int(expected))
		b.scales = make([]float32, 0, int(expected))
		b.data = make([]int8, 0, int(expected)*dims)
		b.slotByID = make(map[int64]int, int(expected))
	}
	scratchF32 := make([]float32, dims)
	rowInt8 := make([]int8, dims)
	for rows.Next() {
		var articleID int64
		var publishedAt string
		var blob []byte
		if err := rows.Scan(&articleID, &publishedAt, &blob); err != nil {
			return nil, fmt.Errorf("vector index: scan %s/%d: %w", model, dims, err)
		}
		scale, ok := quantizeBlobInto(blob, dims, scratchF32, rowInt8)
		if !ok {
			return nil, fmt.Errorf("vector index: article %d has a %d-byte embedding, bucket expects %d dims",
				articleID, len(blob), dims)
		}
		published, err := ParseTime(publishedAt)
		if err != nil {
			return nil, err
		}
		b.ids = append(b.ids, articleID)
		b.publishedNano = append(b.publishedNano, published.UnixNano())
		b.scales = append(b.scales, scale)
		b.data = append(b.data, rowInt8...)
		b.slotByID[articleID] = len(b.ids) - 1
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector index: iterate %s/%d: %w", model, dims, err)
	}
	return b, nil
}

// quantizedRow is one embedding decoded and quantized before the index lock is
// taken.
type quantizedRow struct {
	articleID     int64
	publishedNano int64
	values        []int8
	scale         float32
}

// fetchRowsAfter reads rows with rowid greater than afterRowID. Rows that were
// already appended by Upsert update their existing slot when applied instead of
// being duplicated.
func (v *VectorIndex) fetchRowsAfter(ctx context.Context, model string, dims int, afterRowID int64) ([]quantizedRow, error) {
	rows, err := v.db.Query(ctx, `
		SELECT e.article_id, a.published_at, e.embedding
		FROM article_embeddings e
		JOIN articles a ON a.id = e.article_id
		WHERE e.model = ? AND e.dims = ? AND e.rowid > ?
		ORDER BY e.rowid`,
		model, dims, afterRowID)
	if err != nil {
		return nil, fmt.Errorf("vector index: append %s/%d: %w", model, dims, err)
	}
	defer rows.Close()

	scratchF32 := make([]float32, dims)
	result := make([]quantizedRow, 0, 16)
	for rows.Next() {
		var articleID int64
		var publishedAt string
		var blob []byte
		if err := rows.Scan(&articleID, &publishedAt, &blob); err != nil {
			return nil, fmt.Errorf("vector index: scan appended %s/%d: %w", model, dims, err)
		}
		values := make([]int8, dims)
		scale, ok := quantizeBlobInto(blob, dims, scratchF32, values)
		if !ok {
			return nil, fmt.Errorf("vector index: article %d has a %d-byte embedding, bucket expects %d dims",
				articleID, len(blob), dims)
		}
		published, err := ParseTime(publishedAt)
		if err != nil {
			return nil, err
		}
		result = append(result, quantizedRow{
			articleID:     articleID,
			publishedNano: published.UnixNano(),
			values:        values,
			scale:         scale,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector index: iterate appended %s/%d: %w", model, dims, err)
	}
	return result, nil
}

// rerankExact fetches the exact float32 embeddings for candidates and
// recomputes their cosine similarity against the original query vector.
func (v *VectorIndex) rerankExact(ctx context.Context, q VectorSearchQuery, candidates candidateHeap) ([]VectorMatch, error) {
	ids := make([]int64, len(candidates))
	for i, c := range candidates {
		ids[i] = c.id
	}

	rows, err := v.db.Query(ctx, `
		SELECT article_id, embedding
		FROM article_embeddings
		WHERE model = ? AND article_id IN (SELECT value FROM json_each(?))`,
		q.Model, JSONInt64s(ids))
	if err != nil {
		return nil, fmt.Errorf("vector search: rerank: %w", err)
	}
	defer rows.Close()

	exact := make(map[int64]float64, len(ids))
	for rows.Next() {
		var articleID int64
		var blob []byte
		if err := rows.Scan(&articleID, &blob); err != nil {
			return nil, fmt.Errorf("vector search: rerank scan: %w", err)
		}
		vec, err := DecodeVector(blob)
		if err != nil {
			return nil, err
		}
		exact[articleID] = CosineSimilarity(q.Query, vec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector search: rerank iterate: %w", err)
	}

	matches := make([]VectorMatch, 0, len(candidates))
	for _, c := range candidates {
		sim, ok := exact[c.id]
		if !ok || (q.HasMinSimilarity && sim < q.MinSimilarity) {
			continue
		}
		matches = append(matches, VectorMatch{ArticleID: c.id, Similarity: sim})
	}
	sortMatches(matches)
	if len(matches) > q.Limit {
		matches = matches[:q.Limit]
	}
	return matches, nil
}

// set updates or appends one vector. It reports true when a new slot was
// appended.
func (b *vectorBucket) set(articleID int64, vec []float32, publishedAt time.Time) bool {
	q, scale := quantizeVector(vec)
	return b.setQuantized(articleID, q, scale, publishedAt.UnixNano())
}

// setQuantized is set for vectors that were already quantized outside the
// index lock. It reports true when a new slot was appended.
func (b *vectorBucket) setQuantized(articleID int64, values []int8, scale float32, publishedNano int64) bool {
	if len(values) != b.dims {
		return false
	}
	if slot, ok := b.slotByID[articleID]; ok {
		copy(b.data[slot*b.dims:], values)
		b.scales[slot] = scale
		b.publishedNano[slot] = publishedNano
		return false
	}
	b.appendQuantized(articleID, quantizedVector{values: values, scale: scale}, publishedNano)
	return true
}

func (b *vectorBucket) appendQuantized(articleID int64, q quantizedVector, publishedNano int64) {
	values := q.values
	if len(values) != b.dims {
		// Keep len(b.data) == len(b.ids)*b.dims even if a wrong-width vector
		// reaches this point; zero-padding preserves the slab invariant.
		values = make([]int8, b.dims)
		copy(values, q.values)
	}
	b.ids = append(b.ids, articleID)
	b.publishedNano = append(b.publishedNano, publishedNano)
	b.scales = append(b.scales, q.scale)
	b.data = append(b.data, values...)
	b.slotByID[articleID] = len(b.ids) - 1
}

type quantizedVector struct {
	values []int8
	scale  float32
}

func quantizeVector(vec []float32) ([]int8, float32) {
	out := make([]int8, len(vec))
	scale, _ := quantizeFloatInto(vec, out)
	return out, scale
}

// quantizeFloatInto L2-normalizes vec and quantizes it into dst without
// allocating. Zero, NaN, and Inf vectors have no direction: they become
// all-zero output with scale 0 so slab rows stay aligned.
func quantizeFloatInto(vec []float32, dst []int8) (float32, bool) {
	if len(dst) < len(vec) {
		return 0, false
	}
	dst = dst[:len(vec)]
	var sum float64
	for _, f := range vec {
		sum += float64(f) * float64(f)
	}
	norm := math.Sqrt(sum)
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		clear(dst)
		return 0, true
	}
	maxAbs := 0.0
	for _, f := range vec {
		normalized := float32(float64(f) / norm)
		if a := math.Abs(float64(normalized)); a > maxAbs {
			maxAbs = a
		}
	}
	clear(dst)
	if maxAbs == 0 {
		return 0, true
	}
	scale := float32(maxAbs / 127.0)
	if scale == 0 {
		return 0, true
	}
	for i, f := range vec {
		normalized := float32(float64(f) / norm)
		dst[i] = int8(math.Round(float64(normalized) / float64(scale)))
	}
	return scale, true
}

// quantizeBlobInto decodes a little-endian float32 BLOB into scratchF32 and
// quantizes it into dstInt8. Both destinations are reused by the caller, so
// loading a bucket does not allocate per row. It reports false when the BLOB
// width does not match dims or either scratch buffer is too small.
func quantizeBlobInto(blob []byte, dims int, scratchF32 []float32, dstInt8 []int8) (float32, bool) {
	if dims < 0 || len(blob) != dims*4 || len(scratchF32) < dims || len(dstInt8) < dims {
		return 0, false
	}
	vec := scratchF32[:dims]
	for i := range vec {
		vec[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return quantizeFloatInto(vec, dstInt8[:dims])
}

type candidate struct {
	id  int64
	sim float64
}

type candidateHeap []candidate

func (h candidateHeap) Len() int { return len(h) }

func (h candidateHeap) Less(i, j int) bool {
	if h[i].sim != h[j].sim {
		return h[i].sim < h[j].sim
	}
	// On equal similarity the larger ID is worse, so it is popped first.
	return h[i].id > h[j].id
}

func (h candidateHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }

func (h *candidateHeap) Push(x any) {
	*h = append(*h, x.(candidate))
}

func (h *candidateHeap) Pop() any {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

func candidateBetter(a, b candidate) bool {
	if a.sim != b.sim {
		return a.sim > b.sim
	}
	return a.id < b.id
}

func (h *candidateHeap) pushCapped(c candidate, k int) {
	if k <= 0 {
		return
	}
	if len(*h) < k {
		heap.Push(h, c)
		return
	}
	if candidateBetter(c, (*h)[0]) {
		(*h)[0] = c
		heap.Fix(h, 0)
	}
}

type vectorFilter struct {
	afterNano       *int64
	beforeNano      *int64
	beforeInclusive bool
	exclude         map[int64]struct{}
	minApprox       float64
}

func (f vectorFilter) allows(id, publishedNano int64) bool {
	if f.exclude != nil {
		if _, skip := f.exclude[id]; skip {
			return false
		}
	}
	if f.afterNano != nil && publishedNano < *f.afterNano {
		return false
	}
	if f.beforeNano != nil {
		if f.beforeInclusive {
			if publishedNano > *f.beforeNano {
				return false
			}
		} else if publishedNano >= *f.beforeNano {
			return false
		}
	}
	return true
}

// scanBucket filters and scans every shard in parallel when the bucket is
// large, merging each shard's bounded candidate heap.
func scanBucket(b *vectorBucket, query []int8, queryScale float32, filter vectorFilter, candidateLimit int) candidateHeap {
	shards := 1
	if len(b.ids) >= 2048 {
		shards = runtime.NumCPU()
		if shards > 8 {
			shards = 8
		}
	}

	merged := make(candidateHeap, 0, candidateLimit)
	if shards <= 1 {
		local := scanRange(b, query, queryScale, filter, 0, len(b.ids), candidateLimit)
		for _, c := range local {
			merged.pushCapped(c, candidateLimit)
		}
		return merged
	}

	heaps := make([]candidateHeap, shards)
	var wg sync.WaitGroup
	chunk := (len(b.ids) + shards - 1) / shards
	for shard := 0; shard < shards; shard++ {
		lo := shard * chunk
		if lo >= len(b.ids) {
			break
		}
		hi := lo + chunk
		if hi > len(b.ids) {
			hi = len(b.ids)
		}
		wg.Add(1)
		go func(shard, lo, hi int) {
			defer wg.Done()
			heaps[shard] = scanRange(b, query, queryScale, filter, lo, hi, candidateLimit)
		}(shard, lo, hi)
	}
	wg.Wait()

	for _, local := range heaps {
		for _, c := range local {
			merged.pushCapped(c, candidateLimit)
		}
	}
	return merged
}

func scanRange(b *vectorBucket, query []int8, queryScale float32, filter vectorFilter, lo, hi, candidateLimit int) candidateHeap {
	local := make(candidateHeap, 0, candidateLimit)
	dims := b.dims
	for idx := lo; idx < hi; idx++ {
		if !filter.allows(b.ids[idx], b.publishedNano[idx]) {
			continue
		}
		dot := dotInt8(b.data[idx*dims:(idx+1)*dims], query)
		sim := float64(dot) * float64(queryScale) * float64(b.scales[idx])
		if sim < filter.minApprox {
			continue
		}
		local.pushCapped(candidate{id: b.ids[idx], sim: sim}, candidateLimit)
	}
	return local
}

// dotInt8 computes the dot product of two int8 vectors with an 8-way
// unrolled inner loop. int8*int8 fits in int32 even for 3584 dimensions.
func dotInt8(a, b []int8) int32 {
	var sum int32
	n := len(a)
	i := 0
	for ; i+8 <= n; i += 8 {
		sum += int32(a[i])*int32(b[i]) +
			int32(a[i+1])*int32(b[i+1]) +
			int32(a[i+2])*int32(b[i+2]) +
			int32(a[i+3])*int32(b[i+3]) +
			int32(a[i+4])*int32(b[i+4]) +
			int32(a[i+5])*int32(b[i+5]) +
			int32(a[i+6])*int32(b[i+6]) +
			int32(a[i+7])*int32(b[i+7])
	}
	for ; i < n; i++ {
		sum += int32(a[i]) * int32(b[i])
	}
	return sum
}

func sortMatches(matches []VectorMatch) {
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].Similarity != matches[j].Similarity {
			return matches[i].Similarity > matches[j].Similarity
		}
		return matches[i].ArticleID < matches[j].ArticleID
	})
}
