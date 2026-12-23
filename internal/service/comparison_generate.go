package service

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

const (
	comparisonMaxSources     = 8
	comparisonMaxSourceRunes = 4000
	comparisonTimeout        = 3 * time.Minute
	comparisonStoreTimeout   = 10 * time.Second
	// A single-source claim is dropped when another source also seems to
	// make it.
	comparisonElsewhereThreshold = 0.5
	// Text runs to about 4 characters per token. More than 6 means the server
	// dropped part of the input.
	comparisonRunesPerToken    = 4
	comparisonMaxRunesPerToken = 6
	// comparisonVersion changes when the same inputs would be compared
	// differently, which marks stored comparisons outdated.
	comparisonVersion = 1
)

var (
	// ErrComparisonContext reports that the sources do not fit the summary
	// model's context window.
	ErrComparisonContext = errors.New("comparison does not fit the model's context window")

	// ErrComparisonFailed reports that the AI provider failed or did not
	// return a usable comparison.
	ErrComparisonFailed = errors.New("comparison failed")

	// ErrComparisonUnverified reports that nothing is left to show because the
	// model's statements failed the checks, which says nothing about whether
	// the sources differ.
	ErrComparisonUnverified = errors.New("no statement in the comparison could be verified")
)

// ComparisonAI is what generating a comparison needs. A nil LLM turns
// generation off, and a nil Decider leaves single-source claims out.
type ComparisonAI struct {
	LLM          model.TextGenerator
	LLMModel     string
	Decider      model.Decider
	DeciderModel string
}

// comparisonInput is one article as the model reads it.
type comparisonInput struct {
	articleID int64
	source    string
	title     string
	published time.Time
	text      string
	truncated bool
	fullText  bool
}

// storedComparison is the result_json of a stored comparison.
type storedComparison struct {
	Result    model.ComparisonResult `json:"result"`
	Shortened bool                   `json:"shortened"`
	// SingleSourceSkipped is empty when the claims were checked.
	SingleSourceSkipped string `json:"single_source_skipped"`
	// ArticleIDs lists every article the story had, to count new sources.
	ArticleIDs []int64 `json:"article_ids"`
	// NoneFailed is set on an empty result when the model's statements did
	// not fail the checks. Earlier versions stored both kinds of empty result.
	NoneFailed bool `json:"none_failed,omitempty"`
}

func statementCount(result model.ComparisonResult) int {
	return len(result.Shared) + len(result.SingleSource) + len(result.Conflicts)
}

// comparisonRun is one generation that several requests can wait for.
type comparisonRun struct {
	done chan struct{}
	err  error
}

// GenerateClusterComparison compares a cluster's sources with the AI models,
// stores the result, and returns the comparison. Requests for a cluster that
// is already being compared share that run. The run does not stop when ctx is
// canceled, so a reader who leaves finds the result later.
func (s *ComparisonService) GenerateClusterComparison(ctx context.Context, clusterID int64) (*model.ClusterComparison, error) {
	if s.ai.LLM == nil {
		return nil, ErrUnavailable
	}
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return nil, ErrUnavailable
	}
	run := s.runs[clusterID]
	if run == nil {
		run = &comparisonRun{done: make(chan struct{})}
		s.runs[clusterID] = run
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer close(run.done)
			defer func() {
				s.mu.Lock()
				delete(s.runs, clusterID)
				s.mu.Unlock()
			}()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("compare story sources panicked", "cluster_id", clusterID,
						"panic", r, "stack", string(debug.Stack()))
					run.err = fmt.Errorf("compare cluster %d: panic: %v", clusterID, r)
				}
			}()
			run.err = s.generate(s.base, clusterID)
		}()
	}
	s.mu.Unlock()

	select {
	case <-run.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if run.err != nil {
		return nil, run.err
	}
	return s.GetClusterComparison(ctx, clusterID)
}

// Shutdown stops comparisons in progress and waits for them, so that none is
// still using the database when it closes. Later requests are refused.
func (s *ComparisonService) Shutdown() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.stop()
	s.wg.Wait()
}

func (s *ComparisonService) generate(ctx context.Context, clusterID int64) error {
	aiCtx, cancel := context.WithTimeout(ctx, comparisonTimeout)
	defer cancel()

	comparison, members, err := s.sources(aiCtx, clusterID)
	if err != nil {
		return err
	}
	// Ungrouped copies would count as sources that agree with each other.
	if comparison.IndependentSourceCount == nil && s.grouper != nil {
		if err := s.grouper.RecomputeCluster(aiCtx, clusterID); err != nil {
			return fmt.Errorf("group sources before comparing: %w", err)
		}
		if comparison, members, err = s.sources(aiCtx, clusterID); err != nil {
			return err
		}
	}
	if len(comparison.Groups) < 2 {
		return nil
	}
	settings, prompt, err := s.comparisonSetup(aiCtx)
	if err != nil {
		return err
	}
	inputs := comparisonInputs(comparison.Groups, members, settings.ComparisonTextLimit)
	hash := comparisonHash(inputs, prompt, s.ai.LLMModel)

	started := time.Now()
	output, err := s.askComparison(aiCtx, prompt, inputs)
	shortened := false
	if errors.Is(err, model.ErrInputTooLong) {
		shortened = true
		inputs = capComparisonInputs(inputs, comparisonShare(settings.ComparisonTextLimit, len(inputs))/2)
		output, err = s.askComparison(aiCtx, prompt, inputs)
		if errors.Is(err, model.ErrInputTooLong) {
			err = ErrComparisonContext
		}
	}
	if err != nil {
		slog.Error("compare story sources", "cluster_id", clusterID, "sources", len(inputs), "error", err)
		if errors.Is(err, ErrComparisonContext) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return fmt.Errorf("%w: %w", ErrComparisonFailed, err)
	}

	checked := checkComparison(output, inputs)
	returned := len(output.Shared) + len(output.SingleSource) + len(output.Conflicts)
	stored := storedComparison{Result: checked, Shortened: shortened}
	if !settings.CheckSingleSource {
		stored.Result.SingleSource = []model.ComparisonStatement{}
		stored.SingleSourceSkipped = model.ComparisonSingleSourceOff
	} else if single, err := s.onlyOneReports(aiCtx, stored.Result.SingleSource, inputs); err != nil {
		slog.Error("check single-source claims", "cluster_id", clusterID, "error", err)
		stored.Result.SingleSource = []model.ComparisonStatement{}
		stored.SingleSourceSkipped = model.ComparisonSingleSourceUnavailable
	} else {
		stored.Result.SingleSource = single
	}
	kept := statementCount(stored.Result)
	if kept == 0 && failedChecks(output, checked, settings.CheckSingleSource) {
		slog.Error("compare story sources", "cluster_id", clusterID, "sources", len(inputs),
			"returned", returned, "error", ErrComparisonUnverified)
		return ErrComparisonUnverified
	}
	stored.NoneFailed = kept == 0
	for _, input := range inputs {
		text := model.ComparisonTextPartial
		if input.fullText {
			text = model.ComparisonTextFull
		}
		stored.Result.Sources = append(stored.Result.Sources, model.ComparisonSource{
			ArticleID: input.articleID, Text: text, Truncated: input.truncated,
		})
	}
	for _, member := range members {
		stored.ArticleIDs = append(stored.ArticleIDs, member.articleID)
	}
	slog.Info("compared story sources", "cluster_id", clusterID, "sources", len(inputs),
		"shortened", shortened,
		"returned", returned,
		"kept", kept,
		"duration_ms", time.Since(started).Milliseconds())

	// The models have been paid for, so running out of time or shutting down
	// must not lose the result.
	storeCtx, cancelStore := context.WithTimeout(context.WithoutCancel(ctx), comparisonStoreTimeout)
	defer cancelStore()
	return s.storeComparison(storeCtx, clusterID, hash, stored)
}

func (s *ComparisonService) storeComparison(ctx context.Context, clusterID int64, hash string, stored storedComparison) error {
	raw, err := json.Marshal(stored)
	if err != nil {
		return fmt.Errorf("encode comparison of cluster %d: %w", clusterID, err)
	}
	// The story can be deleted while its sources are being compared.
	result, err := s.db.Exec(ctx, `
		INSERT INTO story_comparisons (cluster_id, input_hash, model, result_json, generated_at)
		SELECT id, ?, ?, ?, ? FROM story_clusters WHERE id = ?
		ON CONFLICT (cluster_id) DO UPDATE SET
			input_hash = excluded.input_hash,
			model = excluded.model,
			result_json = excluded.result_json,
			generated_at = excluded.generated_at`,
		hash, s.ai.LLMModel, string(raw), db.Now(), clusterID)
	if err != nil {
		return fmt.Errorf("store comparison of cluster %d: %w", clusterID, err)
	}
	if stored, err := result.RowsAffected(); err != nil {
		return fmt.Errorf("store comparison of cluster %d: %w", clusterID, err)
	} else if stored == 0 {
		return ErrNotFound
	}
	return nil
}

// comparisonSetup returns the settings and prompt a comparison is made with.
func (s *ComparisonService) comparisonSetup(ctx context.Context) (model.AISettings, string, error) {
	settings, err := NewAISettingsService(s.db).GetAISettings(ctx)
	if err != nil {
		return settings, "", err
	}
	prompt, err := NewPromptService(s.db).ResolvePrompt(ctx, model.PromptStoryComparison)
	return settings, prompt, err
}

// attachStored adds the stored comparison to one built from the current
// sources, leaving out whatever those sources no longer support.
func (s *ComparisonService) attachStored(ctx context.Context, comparison *model.ClusterComparison, members []comparisonMember) error {
	var hash, llmModel, raw string
	var generatedAt time.Time
	err := s.db.QueryRow(ctx, `
		SELECT input_hash, model, result_json, generated_at FROM story_comparisons WHERE cluster_id = ?`,
		comparison.ClusterID).Scan(&hash, &llmModel, &raw, db.ScanTime(&generatedAt))
	if errors.Is(err, db.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load stored comparison of cluster %d: %w", comparison.ClusterID, err)
	}
	var stored storedComparison
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		slog.Error("ignore unreadable comparison", "cluster_id", comparison.ClusterID, "error", err)
		return nil
	}
	if statementCount(stored.Result) == 0 && !stored.NoneFailed {
		return nil
	}
	settings, prompt, err := s.comparisonSetup(ctx)
	if err != nil {
		return err
	}

	groupOf := make(map[int64]int64, len(members))
	for _, group := range comparison.Groups {
		for _, id := range comparisonGroupIDs(group) {
			groupOf[id] = group.ArticleID
		}
	}
	comparedCount := len(stored.Result.Sources)
	result := supportedComparison(stored.Result, func(id int64) (int64, bool) {
		group, known := groupOf[id]
		return group, known
	})
	result.Sources = slices.DeleteFunc(result.Sources, func(source model.ComparisonSource) bool {
		_, known := groupOf[source.ArticleID]
		return !known
	})
	skipped := stored.SingleSourceSkipped
	if !settings.CheckSingleSource {
		skipped = model.ComparisonSingleSourceOff
		result.SingleSource = []model.ComparisonStatement{}
	}

	inputs := comparisonInputs(comparison.Groups, members, settings.ComparisonTextLimit)
	// With AI turned off there is no other model to compare with.
	if s.ai.LLM != nil {
		llmModel = s.ai.LLMModel
	}
	// Counted apart from the hash, which only covers the sources with the
	// most text when a story has more than can be compared.
	for _, group := range comparison.Groups {
		if !slices.ContainsFunc(comparisonGroupIDs(group), func(id int64) bool {
			return slices.Contains(stored.ArticleIDs, id)
		}) {
			comparison.NewSourceCount++
		}
	}
	// Turning the check on asks for something this comparison did not do.
	turnedOn := settings.CheckSingleSource && skipped == model.ComparisonSingleSourceOff
	comparison.Status = model.ComparisonStatusReady
	if turnedOn || comparison.NewSourceCount > 0 || hash != comparisonHash(inputs, prompt, llmModel) {
		comparison.Status = model.ComparisonStatusOutdated
	}
	comparison.Comparison = &result
	comparison.ComparedSourceCount = comparedCount
	comparison.Shortened = stored.Shortened
	comparison.SingleSourceChecked = skipped == ""
	comparison.SingleSourceSkipped = skipped
	comparison.GeneratedAt = &generatedAt
	return nil
}

func comparisonGroupIDs(group model.ComparisonGroup) []int64 {
	return slices.Concat([]int64{group.ArticleID}, group.ReprintIDs, group.SameFeedIDs, group.LinkPostIDs)
}

// comparisonShare is how much of each article is sent when n are compared.
func comparisonShare(textLimit, n int) int {
	return min(comparisonMaxSourceRunes, textLimit/max(n, 1))
}

// comparisonInputs picks the article with the most text from each source, and
// from more than 8 sources the ones with the most text, then the newest. The
// articles stay in publishing order and get equal shares of textLimit.
func comparisonInputs(groups []model.ComparisonGroup, members []comparisonMember, textLimit int) []comparisonInput {
	byID := make(map[int64]comparisonMember, len(members))
	for _, member := range members {
		byID[member.articleID] = member
	}
	picked := make([]comparisonMember, 0, len(groups))
	for _, group := range groups {
		best := byID[group.ArticleID]
		// A link post only points at the article it was grouped with.
		for _, id := range slices.Concat(group.ReprintIDs, group.SameFeedIDs) {
			if member := byID[id]; utf8.RuneCountInString(member.text) > utf8.RuneCountInString(best.text) {
				best = member
			}
		}
		picked = append(picked, best)
	}
	if len(picked) > comparisonMaxSources {
		slices.SortStableFunc(picked, func(a, b comparisonMember) int {
			return cmp.Or(
				cmp.Compare(utf8.RuneCountInString(b.text), utf8.RuneCountInString(a.text)),
				b.publishedAt.Compare(a.publishedAt),
				cmp.Compare(a.articleID, b.articleID),
			)
		})
		picked = picked[:comparisonMaxSources]
	}
	slices.SortStableFunc(picked, func(a, b comparisonMember) int {
		return cmp.Or(a.publishedAt.Compare(b.publishedAt), cmp.Compare(a.articleID, b.articleID))
	})

	inputs := make([]comparisonInput, len(picked))
	for i, member := range picked {
		inputs[i] = comparisonInput{
			articleID: member.articleID,
			source:    member.feedTitle,
			title:     member.title,
			published: member.publishedAt,
			text:      member.text,
			fullText:  member.fullText,
		}
	}
	return capComparisonInputs(inputs, comparisonShare(textLimit, len(inputs)))
}

// capComparisonInputs cuts the text of each input to limit characters.
func capComparisonInputs(inputs []comparisonInput, limit int) []comparisonInput {
	for i := range inputs {
		if utf8.RuneCountInString(inputs[i].text) > limit {
			inputs[i].text = coverageTruncate(inputs[i].text, limit)
			inputs[i].truncated = true
		}
	}
	return inputs
}

// comparisonHash identifies everything that shapes a comparison. The text
// limit counts only through the text it leaves, because it often changes
// nothing.
func comparisonHash(inputs []comparisonInput, prompt, llmModel string) string {
	parts := []string{strconv.Itoa(comparisonVersion), llmModel, prompt}
	for _, input := range inputs {
		parts = append(parts, strconv.FormatInt(input.articleID, 10), input.title, input.text)
	}
	hash := sha256.New()
	for _, part := range parts {
		// Lengths keep text from moving between neighboring parts unnoticed.
		fmt.Fprintf(hash, "%d:%s", len(part), part)
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// askComparison sends the articles to the summary model. It returns
// model.ErrInputTooLong when the provider rejects their length, and
// ErrComparisonContext when it silently read only part of them.
func (s *ComparisonService) askComparison(ctx context.Context, prompt string, inputs []comparisonInput) (comparisonOutput, error) {
	var text strings.Builder
	fmt.Fprintf(&text, "%d sources report this story.\n", len(inputs))
	for _, input := range inputs {
		fmt.Fprintf(&text, "\nArticle ID: %d\nSource: %s\nPublished: %s\nHeadline: %s\nText:\n%s\n",
			input.articleID, input.source, input.published.UTC().Format(time.RFC3339), input.title, input.text)
	}

	var output comparisonOutput
	var usage model.TokenUsage
	var err error
	if metered, ok := s.ai.LLM.(model.MeteredTextGenerator); ok {
		usage, err = metered.GenerateJSONWithUsage(ctx, s.ai.LLMModel, prompt, text.String(), &output)
	} else {
		err = s.ai.LLM.GenerateJSON(ctx, s.ai.LLMModel, prompt, text.String(), &output)
	}
	// A cut input often breaks the reply too, so check it before the error.
	sent := utf8.RuneCountInString(prompt) + utf8.RuneCountInString(text.String())
	if inputWasCut(usage.InputTokens, sent) {
		return output, fmt.Errorf("%w: read %d tokens of %d characters", ErrComparisonContext, usage.InputTokens, sent)
	}
	if err != nil {
		return output, err
	}
	if output.Shared == nil && output.SingleSource == nil && output.Conflicts == nil {
		return output, errors.New("model reply has none of the expected lists")
	}
	return output, nil
}

// inputWasCut reports whether a server read only part of an input of sent
// characters. Current Ollama versions cut long input to about half the context
// window, which leaves far too few tokens. Older ones cut it to exactly the
// window, a multiple of 1,024.
func inputWasCut(tokens, sent int) bool {
	if tokens <= 0 {
		return false
	}
	filledWindow := tokens >= 2048 && tokens%1024 == 0 && tokens*comparisonRunesPerToken < sent
	return filledWindow || tokens*comparisonMaxRunesPerToken < sent
}

// onlyOneReports asks the decision model whether any other compared source
// also makes each claim, and keeps the claims that none does. It sends one
// request per source and none when there is nothing to check.
func (s *ComparisonService) onlyOneReports(ctx context.Context, claims []model.ComparisonStatement, inputs []comparisonInput) ([]model.ComparisonStatement, error) {
	if len(claims) == 0 {
		return claims, nil
	}
	if s.ai.Decider == nil {
		return nil, errors.New("no decision model")
	}
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		firstErr  error
		elsewhere = make([]bool, len(claims))
	)
	for _, input := range inputs {
		questions := make(map[string]string, len(claims))
		for i, claim := range claims {
			if claim.Evidence[0].ArticleID != input.articleID {
				questions[strconv.Itoa(i)] = "Does this article also report the following? " + claim.Text
			}
		}
		if len(questions) == 0 {
			continue
		}
		wg.Go(func() {
			state := fmt.Sprintf("Source: %s\nHeadline: %s\nText:\n%s", input.source, input.title, input.text)
			scores, err := s.ai.Decider.Decide(ctx, s.ai.DeciderModel, state, questions)
			mu.Lock()
			defer mu.Unlock()
			for key := range questions {
				score, answered := scores[key]
				if err == nil && !answered {
					err = fmt.Errorf("no answer about claim %s", key)
				}
				if i, _ := strconv.Atoi(key); score >= comparisonElsewhereThreshold {
					elsewhere[i] = true
				}
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		})
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	kept := []model.ComparisonStatement{}
	for i, claim := range claims {
		if !elsewhere[i] {
			kept = append(kept, claim)
		}
	}
	return kept, nil
}
