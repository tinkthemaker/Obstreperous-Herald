package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
	"github.com/obra/edition/internal/service"
)

// comparisonLLM replies with reply, or with whatever respond decides.
type comparisonLLM struct {
	mu      sync.Mutex
	reply   string
	usage   int
	respond func(call int, input string) (string, error)
	inputs  []string
}

func (l *comparisonLLM) GenerateJSON(ctx context.Context, modelName, instructions, input string, out any) error {
	_, err := l.GenerateJSONWithUsage(ctx, modelName, instructions, input, out)
	return err
}

func (l *comparisonLLM) GenerateJSONWithUsage(_ context.Context, _, _, input string, out any) (model.TokenUsage, error) {
	l.mu.Lock()
	l.inputs = append(l.inputs, input)
	call, reply, usage, respond := len(l.inputs), l.reply, l.usage, l.respond
	l.mu.Unlock()
	if respond != nil {
		var err error
		if reply, err = respond(call, input); err != nil {
			return model.TokenUsage{}, err
		}
	}
	return model.TokenUsage{InputTokens: usage}, json.Unmarshal([]byte(reply), out)
}

func (l *comparisonLLM) calls() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.inputs)
}

// comparisonDecider says yes when the state contains any of its phrases.
type comparisonDecider struct {
	mu     sync.Mutex
	yes    []string
	err    error
	states []string
	asked  []int
}

func (d *comparisonDecider) Decide(_ context.Context, _, state string, prompts map[string]string) (map[string]float64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states = append(d.states, state)
	d.asked = append(d.asked, len(prompts))
	if d.err != nil {
		return nil, d.err
	}
	scores := make(map[string]float64)
	for key := range prompts {
		scores[key] = 0.1
		for _, phrase := range d.yes {
			if strings.Contains(state, phrase) {
				scores[key] = 0.5
			}
		}
	}
	return scores, nil
}

type comparisonStory struct {
	d       *db.DB
	cluster int64
	ids     []int64
	llm     *comparisonLLM
	decider *comparisonDecider
	service *service.ComparisonService
}

const (
	wireText  = "The regulator opened a formal inquiry on Monday. The deal is worth $14 billion, the companies said. They offered to sell two factories."
	vergeText = "Officials said the regulator opened a formal inquiry on Monday. Analysts put the deal at $12.5 billion."
	arsText   = "On Monday the regulator opened a formal inquiry. The deal is worth “$14 billion, the companies said” again."
)

// newComparisonStory seeds one article per text, each from its own source and
// an hour after the one before.
func newComparisonStory(t *testing.T, texts ...string) *comparisonStory {
	t.Helper()
	d := db.NewTestDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	story := &comparisonStory{d: d, llm: &comparisonLLM{}, decider: &comparisonDecider{}}
	for i, text := range texts {
		story.ids = append(story.ids, seedArticle(t, d, seedFeed(t, d, fmt.Sprintf("Source %d", i+1)),
			articleSpec{Title: fmt.Sprintf("Headline %d", i+1), ExtractedText: text, PublishedAt: now.Add(time.Duration(i) * time.Hour)}))
	}
	story.cluster = seedCluster(t, d, "Merger", now, story.ids...)
	for _, id := range story.ids {
		setSourceGroup(t, d, id, id, "")
	}
	story.group(t)
	story.service = service.NewComparisonService(d).WithAI(service.ComparisonAI{
		LLM: story.llm, LLMModel: "test-llm", Decider: story.decider, DeciderModel: "test-decider",
	})
	return story
}

// group stores a source count, as grouping does.
func (s *comparisonStory) group(t *testing.T) {
	t.Helper()
	execSeed(t, s.d, `UPDATE story_clusters SET independent_source_count = (
		SELECT count(DISTINCT source_group_id) FROM story_cluster_articles WHERE cluster_id = id) WHERE id = ?`, s.cluster)
}

func (s *comparisonStory) generate(t *testing.T) *model.ClusterComparison {
	t.Helper()
	comparison, err := s.service.GenerateClusterComparison(context.Background(), s.cluster)
	if err != nil {
		t.Fatalf("GenerateClusterComparison: %v", err)
	}
	return comparison
}

func (s *comparisonStory) get(t *testing.T) *model.ClusterComparison {
	t.Helper()
	comparison, err := s.service.GetClusterComparison(context.Background(), s.cluster)
	if err != nil {
		t.Fatalf("GetClusterComparison: %v", err)
	}
	return comparison
}

func (s *comparisonStory) turnOffSingleSource(t *testing.T) {
	t.Helper()
	off := false
	if _, err := service.NewAISettingsService(s.d).UpdateAISettings(context.Background(),
		service.AISettingsPatch{CheckSingleSource: &off}); err != nil {
		t.Fatal(err)
	}
}

func (s *comparisonStory) storedRows(t *testing.T) int {
	t.Helper()
	var rows int
	if err := s.d.QueryRow(context.Background(), `SELECT count(*) FROM story_comparisons`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// ev writes one evidence entry, and st one statement.
func ev(id int64, quote string) string {
	return fmt.Sprintf(`{"article_id":%d,"quote":%q}`, id, quote)
}

func st(text string, evidence ...string) string {
	return fmt.Sprintf(`{"text":%q,"evidence":[%s]}`, text, strings.Join(evidence, ","))
}

func reply(shared, single, conflicts []string) string {
	return fmt.Sprintf(`{"shared":[%s],"single_source":[%s],"conflicts":[%s]}`,
		strings.Join(shared, ","), strings.Join(single, ","), strings.Join(conflicts, ","))
}

func conflict(subject string, positions ...string) string {
	return fmt.Sprintf(`{"subject":%q,"positions":[%s]}`, subject, strings.Join(positions, ","))
}

func statementTexts(statements []model.ComparisonStatement) []string {
	texts := []string{}
	for _, statement := range statements {
		texts = append(texts, statement.Text)
	}
	return texts
}

func (s *comparisonStory) usualReply() string {
	a, b, c := s.ids[0], s.ids[1], s.ids[2]
	return reply(
		[]string{st("An inquiry opened on Monday.", ev(a, "opened a formal inquiry on Monday"),
			ev(b, "The REGULATOR  opened a formal inquiry"), ev(c, "the regulator opened a formal inquiry"))},
		[]string{st("The companies offered to sell two factories.", ev(a, "They offered to sell two factories."))},
		[]string{conflict("Deal value",
			st("$14 billion", ev(a, "The deal is worth $14 billion"), ev(c, `worth "$14 billion, the companies said"`)),
			st("$12.5 billion", ev(b, "put the deal at $12.5 billion")))},
	)
}

func TestGenerateComparisonStoresCheckedResult(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	story.llm.reply = story.usualReply()

	before := story.get(t)
	if before.Status != "none" || !before.AIAvailable || before.Comparison != nil {
		t.Fatalf("before generating = %+v", before)
	}
	got := story.generate(t)
	if got.Status != "ready" || got.ComparedSourceCount != 3 || !got.SingleSourceChecked ||
		got.Shortened || got.NewSourceCount != 0 || got.GeneratedAt == nil {
		t.Fatalf("generated = %+v", got)
	}
	result := got.Comparison
	if len(result.Shared) != 1 || len(result.Shared[0].Evidence) != 3 ||
		len(result.SingleSource) != 1 || len(result.Conflicts) != 1 || len(result.Conflicts[0].Positions) != 2 {
		t.Fatalf("result = %+v", result)
	}
	if len(result.Sources) != 3 || result.Sources[0].Text != "full" || result.Sources[0].Truncated {
		t.Errorf("sources = %+v", result.Sources)
	}

	// Reading it back costs nothing and gives the same comparison.
	if again := story.get(t); !reflect.DeepEqual(again, got) {
		t.Errorf("read back = %+v\nwant        %+v", again, got)
	}
	if calls := story.llm.calls(); calls != 1 {
		t.Errorf("model calls = %d, want 1", calls)
	}
	// Two sources could also make the claim, so two requests check it.
	if want := []int{1, 1}; !slices.Equal(story.decider.asked, want) {
		t.Errorf("questions per decision request = %v, want %v", story.decider.asked, want)
	}
	for _, state := range story.decider.states {
		if strings.Contains(state, "Source 1") {
			t.Error("asked the source of a claim whether it makes the claim")
		}
	}
}

func TestGenerateComparisonDropsUnsupportedStatements(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	a, b, c := story.ids[0], story.ids[1], story.ids[2]
	inquiryA, inquiryB := ev(a, "opened a formal inquiry on Monday"), ev(b, "opened a formal inquiry on Monday")
	factories := ev(a, "They offered to sell two factories")
	story.llm.reply = reply(
		[]string{
			st("Unknown article", inquiryA, ev(999, "opened a formal inquiry on Monday")),
			st("Invented quote", inquiryA, ev(b, "the regulator closed the inquiry")),
			st("Quote from another article", inquiryA, ev(b, "They offered to sell two factories")),
			st("One source twice", inquiryA, ev(a, "The regulator opened a formal inquiry")),
			st("Quote too short", inquiryA, ev(b, "a formal inquiry")),
			st("Starts inside a word", inquiryA, ev(b, "ficials said the regulator opened")),
			st("See https://evil.example now", inquiryA, inquiryB),
			st("See [this](evil) now", inquiryA, inquiryB),
			st("<b>Bold</b> claim", inquiryA, inquiryB),
			st(strings.Repeat("long ", 41), inquiryA, inquiryB),
			st("  **Kept**\n statement ", inquiryA, inquiryB),
			fmt.Sprintf(`{"text":"String ID","evidence":[{"article_id":"%d","quote":"opened a formal inquiry on Monday"},%s]}`, a, inquiryB),
			`{"text":"No evidence"}`,
		},
		[]string{
			st("Two sources", inquiryA, inquiryB),
			st("Factories", factories),
		},
		[]string{
			conflict("One position", st("$14 billion", ev(a, "The deal is worth $14 billion"))),
			conflict("One source", st("x", ev(a, "The deal is worth $14 billion")), st("y", factories)),
			conflict("Source on both sides",
				st("x", ev(a, "The deal is worth $14 billion"), inquiryB), st("y", ev(b, "put the deal at $12.5 billion"))),
			conflict("Kept", st("$14 billion", ev(c, "The deal is worth")), st("$12.5 billion", ev(b, "put the deal at $12.5 billion"))),
		},
	)
	result := story.generate(t).Comparison
	if got, want := statementTexts(result.Shared), []string{"Kept statement", "String ID"}; !slices.Equal(got, want) {
		t.Errorf("shared = %q, want %q", got, want)
	}
	if got, want := statementTexts(result.SingleSource), []string{"Factories"}; !slices.Equal(got, want) {
		t.Errorf("single source = %q, want %q", got, want)
	}
	if len(result.Conflicts) != 1 || result.Conflicts[0].Subject != "Kept" {
		t.Errorf("conflicts = %+v, want only the supported one", result.Conflicts)
	}
}

func TestGenerateComparisonFindsNoDifferences(t *testing.T) {
	for name, setup := range map[string]func(*comparisonStory){
		"model finds nothing": func(s *comparisonStory) { s.llm.reply = reply(nil, nil, nil) },
		"only claim is found elsewhere": func(s *comparisonStory) {
			s.llm.reply = reply(nil, []string{st("Factories", ev(s.ids[0], "They offered to sell two factories"))}, nil)
			s.decider.yes = []string{"Source 2"}
		},
		"blank entries": func(s *comparisonStory) {
			s.llm.reply = reply([]string{st("")}, []string{st(" ")}, []string{conflict(""), conflict("Price", st(""))})
		},
		"unverified claim of a kind that is turned off": func(s *comparisonStory) {
			s.turnOffSingleSource(t)
			s.llm.reply = reply(nil, []string{st("Invented", ev(s.ids[0], "nobody wrote this sentence"))}, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			story := newComparisonStory(t, wireText, vergeText)
			setup(story)
			if got := story.generate(t); got.Status != "ready" || len(got.Comparison.SingleSource) != 0 {
				t.Errorf("comparison = %+v, want an empty one stored", got)
			}
		})
	}
}

// A claim that passes the checks and is then left out must not hide that
// everything else failed them.
func TestGenerateComparisonUnverified(t *testing.T) {
	invented := func(s *comparisonStory) string {
		return st("Invented", ev(s.ids[0], "nobody wrote this sentence"), ev(s.ids[1], "nor was this one written"))
	}
	verified := func(s *comparisonStory) []string {
		return []string{st("Factories", ev(s.ids[0], "They offered to sell two factories"))}
	}
	for name, setup := range map[string]func(*comparisonStory){
		"shared":        func(s *comparisonStory) { s.llm.reply = reply([]string{invented(s)}, nil, nil) },
		"single source": func(s *comparisonStory) { s.llm.reply = reply(nil, []string{invented(s)}, nil) },
		"conflict": func(s *comparisonStory) {
			s.llm.reply = reply(nil, nil, []string{conflict("Price", invented(s), invented(s))})
		},
		"other claim turned off": func(s *comparisonStory) {
			s.turnOffSingleSource(t)
			s.llm.reply = reply([]string{invented(s)}, verified(s), nil)
		},
		"other claim found elsewhere": func(s *comparisonStory) {
			s.decider.yes = []string{"Source 2"}
			s.llm.reply = reply([]string{invented(s)}, verified(s), nil)
		},
		"other claim of the same kind found elsewhere": func(s *comparisonStory) {
			s.decider.yes = []string{"Source 2"}
			s.llm.reply = reply(nil, append(verified(s), invented(s)), nil)
		},
		"other claim could not be checked": func(s *comparisonStory) {
			s.decider.err = errors.New("input rejected")
			s.llm.reply = reply([]string{invented(s)}, verified(s), nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			story := newComparisonStory(t, wireText, vergeText)
			setup(story)
			_, err := story.service.GenerateClusterComparison(context.Background(), story.cluster)
			if !errors.Is(err, service.ErrComparisonUnverified) || story.storedRows(t) != 0 {
				t.Errorf("err = %v, stored = %d, want ErrComparisonUnverified and nothing stored", err, story.storedRows(t))
			}
		})
	}
}

// Earlier versions also stored an empty result when every statement failed the
// checks, so an unmarked one says nothing about the sources.
func TestComparisonIgnoresUnmarkedEmptyResult(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText)
	story.llm.reply = reply(nil, nil, nil)
	if got := story.generate(t); got.Status != "ready" {
		t.Fatalf("status = %q, want ready", got.Status)
	}
	execSeed(t, story.d, `UPDATE story_comparisons SET result_json = json_remove(result_json, '$.none_failed')`)
	if got := story.get(t); got.Status != "none" || got.Comparison != nil {
		t.Errorf("comparison = %+v, want none", got)
	}
}

func TestGenerateComparisonLimitsStatements(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText)
	a, b := story.ids[0], story.ids[1]
	shared := st("Shared", ev(a, "opened a formal inquiry on Monday"), ev(b, "opened a formal inquiry on Monday"))
	single := st("Single", ev(a, "They offered to sell two factories"))
	dispute := conflict("Value", st("14", ev(a, "The deal is worth $14 billion")), st("12.5", ev(b, "put the deal at $12.5 billion")))
	story.llm.reply = reply(slices.Repeat([]string{shared}, 9), slices.Repeat([]string{single}, 9), slices.Repeat([]string{dispute}, 9))
	result := story.generate(t).Comparison
	if len(result.Shared) != 5 || len(result.SingleSource) != 5 || len(result.Conflicts) != 3 {
		t.Errorf("kept %d shared, %d single, %d conflicts; want 5, 5, 3",
			len(result.Shared), len(result.SingleSource), len(result.Conflicts))
	}
	if want := []int{5}; !slices.Equal(story.decider.asked, want) {
		t.Errorf("questions = %v, want %v", story.decider.asked, want)
	}
}

func TestGenerateComparisonQuotesInUnspacedScripts(t *testing.T) {
	story := newComparisonStory(t, "規制当局は月曜日に正式な調査を開始した。", "月曜日に正式な調査を開始したと発表。")
	story.llm.reply = reply([]string{st("調査が始まった。",
		ev(story.ids[0], "正式な調査を開始した"), ev(story.ids[1], "正式な調査を開始した"))}, nil, nil)
	if result := story.generate(t).Comparison; len(result.Shared) != 1 {
		t.Errorf("shared = %+v, want the Japanese quote accepted", result.Shared)
	}
}

func TestGenerateComparisonChecksSingleSourceClaims(t *testing.T) {
	t.Run("found elsewhere", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText, arsText)
		story.llm.reply = story.usualReply()
		story.decider.yes = []string{"Source 3"}
		got := story.generate(t)
		if len(got.Comparison.SingleSource) != 0 || !got.SingleSourceChecked {
			t.Errorf("single source = %+v, checked = %v", got.Comparison.SingleSource, got.SingleSourceChecked)
		}
	})
	t.Run("decider fails", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText, arsText)
		story.llm.reply = story.usualReply()
		story.decider.err = errors.New("input rejected")
		got := story.generate(t)
		if len(got.Comparison.SingleSource) != 0 || got.SingleSourceChecked || got.SingleSourceSkipped != "unavailable" {
			t.Errorf("comparison = %+v", got)
		}
		if got.Status != "ready" || len(got.Comparison.Shared) != 1 {
			t.Errorf("the rest was lost: %+v", got)
		}
	})
	t.Run("nothing to check", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText)
		story.llm.reply = reply(nil, nil, nil)
		if got := story.generate(t); !got.SingleSourceChecked || len(story.decider.asked) != 0 {
			t.Errorf("checked = %v, decision requests = %v", got.SingleSourceChecked, story.decider.asked)
		}
	})
	t.Run("turned off", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText, arsText)
		story.llm.reply = story.usualReply()
		settings := service.NewAISettingsService(story.d)
		setCheck := func(on bool) {
			if _, err := settings.UpdateAISettings(context.Background(), service.AISettingsPatch{CheckSingleSource: &on}); err != nil {
				t.Fatal(err)
			}
		}
		setCheck(false)
		got := story.generate(t)
		if len(got.Comparison.SingleSource) != 0 || got.SingleSourceSkipped != "off" || got.Status != "ready" {
			t.Errorf("turned off = %+v", got)
		}
		if len(story.decider.asked) != 0 {
			t.Errorf("decision requests = %v, want none", story.decider.asked)
		}
		// Turning it on asks for more than this comparison did.
		setCheck(true)
		if got := story.get(t); got.Status != "outdated" || got.NewSourceCount != 0 {
			t.Errorf("after turning on = %+v, want outdated", got)
		}
		// Turning it off again hides claims that were checked.
		story.generate(t)
		setCheck(false)
		if got := story.get(t); got.Status != "ready" || len(got.Comparison.SingleSource) != 0 {
			t.Errorf("after hiding = %+v", got)
		}
	})
}

func TestGenerateComparisonPicksAndLimitsSources(t *testing.T) {
	texts := make([]string, 10)
	for i := range texts {
		texts[i] = strings.Repeat(fmt.Sprintf("word%d ", i), 1000+i)
	}
	story := newComparisonStory(t, texts...)
	story.llm.respond = func(int, string) (string, error) {
		var claims []string
		claims = append(claims, st("Claim", ev(story.ids[9], "word9 word9 word9 word9")))
		return reply(nil, claims, nil), nil
	}
	got := story.generate(t)
	if got.ComparedSourceCount != 8 || len(got.Groups) != 10 {
		t.Fatalf("compared %d of %d sources, want 8 of 10", got.ComparedSourceCount, len(got.Groups))
	}
	for i, source := range got.Comparison.Sources {
		if source.ArticleID != story.ids[i+2] || !source.Truncated {
			t.Errorf("source %d = %+v, want article %d cut", i, source, story.ids[i+2])
		}
	}
	if len(story.decider.asked) != 7 {
		t.Errorf("decision requests = %d, want 7", len(story.decider.asked))
	}
	if n := len(story.llm.inputs[0]); n < 8*4000 || n > 8*4000+2000 {
		t.Errorf("input has %d characters, want about 32,000", n)
	}
}

func TestGenerateComparisonUsesCopyWithMostText(t *testing.T) {
	story := newComparisonStory(t, "Only a summary here.", wireText, vergeText)
	// The second article is the full copy of the first, and the feed post
	// has links, so its page text may belong to the page it links to.
	setSourceGroup(t, story.d, story.ids[1], story.ids[0], "reprint")
	execSeed(t, story.d, `UPDATE articles SET linked_urls = '["https://x.example"]', content_text = 'A short note.' WHERE id = ?`, story.ids[2])
	story.group(t)
	story.llm.reply = reply(nil, nil, nil)
	got := story.generate(t)
	want := []model.ComparisonSource{{ArticleID: story.ids[1], Text: "full"}, {ArticleID: story.ids[2], Text: "partial"}}
	if !reflect.DeepEqual(got.Comparison.Sources, want) {
		t.Errorf("sources = %+v, want %+v", got.Comparison.Sources, want)
	}
	if input := story.llm.inputs[0]; strings.Contains(input, "Analysts put the deal") || !strings.Contains(input, "A short note.") {
		t.Errorf("input attributes a linked page's text to the post:\n%s", input)
	}
}

func TestGenerateComparisonSkipsAIForOneSource(t *testing.T) {
	story := newComparisonStory(t, wireText, wireText)
	setSourceGroup(t, story.d, story.ids[1], story.ids[0], "reprint")
	story.group(t)
	if got := story.generate(t); got.Status != "same_text" || got.Comparison != nil {
		t.Errorf("comparison = %+v, want same_text", got)
	}
	if story.llm.calls() != 0 {
		t.Error("called the model for one source")
	}
}

func TestGenerateComparisonGroupsSourcesFirst(t *testing.T) {
	words := make([]string, 120)
	for i := range words {
		words[i] = fmt.Sprintf("word%d", i)
	}
	text := strings.Join(words, " ")
	story := newComparisonStory(t, text, text)
	execSeed(t, story.d, `UPDATE story_cluster_articles SET source_group_id = NULL, source_group_reason = NULL`)
	execSeed(t, story.d, `UPDATE articles SET content_text = extracted_text, author = 'Dana Reporter'`)
	execSeed(t, story.d, `UPDATE story_clusters SET independent_source_count = NULL`)
	story.service.WithSourceGroups(clustering.NewSourceGrouper(story.d))
	if got := story.generate(t); got.Status != "same_text" || story.llm.calls() != 0 {
		t.Errorf("status = %q after %d model calls, want copies grouped before comparing", got.Status, story.llm.calls())
	}
}

func TestGenerateComparisonTooLong(t *testing.T) {
	long := strings.Repeat("filler words go here ", 400)
	tooLong := fmt.Errorf("HTTP 400: %w", model.ErrInputTooLong)

	t.Run("retries once with half the text", func(t *testing.T) {
		story := newComparisonStory(t, long, long+"again")
		story.llm.respond = func(call int, _ string) (string, error) {
			if call == 1 {
				return "", tooLong
			}
			return reply(nil, nil, nil), nil
		}
		got := story.generate(t)
		if !got.Shortened || got.Status != "ready" {
			t.Errorf("comparison = %+v, want a shortened, current one", got)
		}
		first, second := len(story.llm.inputs[0]), len(story.llm.inputs[1])
		if len(story.llm.inputs) != 2 || first < 8000 || second > first*6/10 {
			t.Errorf("input sizes = %d then %d", first, second)
		}
	})
	t.Run("gives up after the retry", func(t *testing.T) {
		story := newComparisonStory(t, long, long+"again")
		story.llm.respond = func(int, string) (string, error) { return "", tooLong }
		_, err := story.service.GenerateClusterComparison(context.Background(), story.cluster)
		if !errors.Is(err, service.ErrComparisonContext) || story.llm.calls() != 2 || story.storedRows(t) != 0 {
			t.Errorf("err = %v after %d calls, %d stored", err, story.llm.calls(), story.storedRows(t))
		}
	})
	for name, broken := range map[string]string{"valid reply": `{"shared":[]}`, "broken reply": "Sure! Here"} {
		t.Run("silently cut, "+name, func(t *testing.T) {
			story := newComparisonStory(t, long, long+"again")
			story.llm.reply, story.llm.usage = broken, 1500
			_, err := story.service.GenerateClusterComparison(context.Background(), story.cluster)
			if !errors.Is(err, service.ErrComparisonContext) || story.storedRows(t) != 0 {
				t.Errorf("err = %v, %d stored", err, story.storedRows(t))
			}
			// Older Ollama versions fill the window exactly.
			story.llm.usage = 2048
			if _, err := story.service.GenerateClusterComparison(context.Background(), story.cluster); !errors.Is(err, service.ErrComparisonContext) {
				t.Errorf("err for a filled window = %v", err)
			}
			story.llm.reply, story.llm.usage = `{"shared":[]}`, 2600
			if got := story.generate(t); got.Status != "ready" {
				t.Errorf("status with full usage = %q", got.Status)
			}
		})
	}
}

func TestGenerateComparisonErrorsKeepTheStoredOne(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	story.llm.reply = story.usualReply()
	want := story.generate(t)
	for name, bad := range map[string]string{"not JSON": "Sure!", "wrong shape": `{"answer":"none"}`, "wrong types": `{"shared":"none"}`} {
		story.llm.reply = bad
		if _, err := story.service.GenerateClusterComparison(context.Background(), story.cluster); !errors.Is(err, service.ErrComparisonFailed) {
			t.Errorf("%s: err = %v, want ErrComparisonFailed", name, err)
		}
	}
	story.llm.reply = reply(
		[]string{st("Invented", ev(story.ids[0], "nobody wrote this sentence"), ev(story.ids[1], "nor was this one written"))}, nil, nil)
	if _, err := story.service.GenerateClusterComparison(context.Background(), story.cluster); !errors.Is(err, service.ErrComparisonUnverified) {
		t.Errorf("nothing verified: err = %v, want ErrComparisonUnverified", err)
	}
	if got := story.get(t); !reflect.DeepEqual(got, want) {
		t.Errorf("stored comparison changed: %+v", got)
	}

	if _, err := story.service.GenerateClusterComparison(context.Background(), 404); !errors.Is(err, service.ErrNotFound) {
		t.Errorf("unknown cluster err = %v", err)
	}
	if _, err := service.NewComparisonService(story.d).GenerateClusterComparison(context.Background(), story.cluster); !errors.Is(err, service.ErrUnavailable) {
		t.Errorf("no AI err = %v", err)
	}
}

func TestComparisonOutdated(t *testing.T) {
	ctx := context.Background()
	changes := map[string]func(*testing.T, *comparisonStory){
		"article text": func(t *testing.T, s *comparisonStory) {
			execSeed(t, s.d, `UPDATE articles SET extracted_text = extracted_text || ' More.' WHERE id = ?`, s.ids[0])
		},
		"prompt": func(t *testing.T, s *comparisonStory) {
			if _, err := service.NewPromptService(s.d).UpdatePrompt(ctx, model.PromptStoryComparison, "Compare."); err != nil {
				t.Fatal(err)
			}
		},
		"model": func(_ *testing.T, s *comparisonStory) {
			s.service = service.NewComparisonService(s.d).WithAI(service.ComparisonAI{LLM: s.llm, LLMModel: "other"})
		},
		"text limit": func(t *testing.T, s *comparisonStory) {
			limit := 8000
			if _, err := service.NewAISettingsService(s.d).UpdateAISettings(ctx, service.AISettingsPatch{ComparisonTextLimit: &limit}); err != nil {
				t.Fatal(err)
			}
		},
		"new sources": func(t *testing.T, s *comparisonStory) {
			for i := range 2 {
				id := seedArticle(t, s.d, seedFeed(t, s.d, fmt.Sprintf("Late %d", i)), articleSpec{Title: "Late", PublishedAt: time.Now()})
				execSeed(t, s.d, `INSERT INTO story_cluster_articles (cluster_id, article_id, source_group_id) VALUES (?, ?, ?)`, s.cluster, id, id)
			}
			s.group(t)
		},
	}
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		t.Run(name, func(t *testing.T) {
			// 8,000 characters for 3 sources cuts the first one.
			story := newComparisonStory(t, wireText+strings.Repeat(" filler", 500), vergeText, arsText)
			story.llm.reply = story.usualReply()
			story.generate(t)
			changes[name](t, story)
			got := story.get(t)
			wantNew := 0
			if name == "new sources" {
				wantNew = 2
			}
			if got.Status != "outdated" || got.NewSourceCount != wantNew || len(got.Comparison.Shared) != 1 {
				t.Errorf("comparison = %+v, want the old one marked outdated with %d new sources", got, wantNew)
			}
			if story.llm.calls() != 1 {
				t.Error("regenerated without being asked")
			}
		})
	}
}

func TestComparisonStaysCurrentWhenTheLimitChangesNothing(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	story.llm.reply = story.usualReply()
	story.generate(t)
	limit := 8000
	if _, err := service.NewAISettingsService(story.d).UpdateAISettings(context.Background(), service.AISettingsPatch{ComparisonTextLimit: &limit}); err != nil {
		t.Fatal(err)
	}
	if got := story.get(t); got.Status != "ready" {
		t.Errorf("status = %q, want ready because the same text would be sent", got.Status)
	}
}

func TestComparisonStaysCurrentWhenAIIsTurnedOff(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	story.llm.reply = story.usualReply()
	story.generate(t)
	story.service = service.NewComparisonService(story.d)
	if got := story.get(t); got.Status != "ready" || got.AIAvailable || got.Comparison == nil {
		t.Errorf("without AI = %+v, want the stored comparison unchanged", got)
	}
}

func TestComparisonCountsNewSourcesThatWereNotPicked(t *testing.T) {
	texts := make([]string, 8)
	for i := range texts {
		texts[i] = strings.Repeat(fmt.Sprintf("word%d ", i), 1000)
	}
	story := newComparisonStory(t, texts...)
	story.llm.reply = reply(nil, nil, nil)
	story.generate(t)
	late := seedArticle(t, story.d, seedFeed(t, story.d, "Late"), articleSpec{Title: "Late", ContentText: "Short.", PublishedAt: time.Now()})
	execSeed(t, story.d, `INSERT INTO story_cluster_articles (cluster_id, article_id, source_group_id) VALUES (?, ?, ?)`, story.cluster, late, late)
	story.group(t)
	if got := story.get(t); got.Status != "outdated" || got.NewSourceCount != 1 {
		t.Errorf("status = %q with %d new sources, want outdated with 1", got.Status, got.NewSourceCount)
	}
	if got := story.generate(t); got.Status != "ready" || got.ComparedSourceCount != 8 {
		t.Errorf("after updating = %q, compared %d", got.Status, got.ComparedSourceCount)
	}
}

func TestComparisonShutdownStopsAndWaits(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	llm := &blockingLLM{started: make(chan struct{})}
	comparisons := service.NewComparisonService(story.d).WithAI(service.ComparisonAI{LLM: llm, LLMModel: "m"})
	failed := make(chan error, 1)
	go func() {
		_, err := comparisons.GenerateClusterComparison(context.Background(), story.cluster)
		failed <- err
	}()
	<-llm.started
	comparisons.Shutdown()
	if !llm.stopped.Load() {
		t.Error("Shutdown returned while a comparison was running")
	}
	if err := <-failed; err == nil {
		t.Error("the stopped comparison reported success")
	}
	if _, err := comparisons.GenerateClusterComparison(context.Background(), story.cluster); !errors.Is(err, service.ErrUnavailable) {
		t.Errorf("request after shutdown err = %v, want ErrUnavailable", err)
	}
}

// blockingLLM runs until its context ends.
type blockingLLM struct {
	started chan struct{}
	stopped atomic.Bool
}

func (l *blockingLLM) GenerateJSON(ctx context.Context, _, _, _ string, _ any) error {
	close(l.started)
	<-ctx.Done()
	l.stopped.Store(true)
	return ctx.Err()
}

func TestComparisonReappliesSupportRulesOnRead(t *testing.T) {
	t.Run("deleted article", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText, arsText)
		story.llm.reply = story.usualReply()
		story.generate(t)
		execSeed(t, story.d, `DELETE FROM articles WHERE id = ?`, story.ids[0])
		got := story.get(t)
		result := got.Comparison
		if got.Status != "outdated" || len(result.Shared) != 1 || len(result.Shared[0].Evidence) != 2 ||
			len(result.SingleSource) != 0 || len(result.Conflicts) != 1 || len(result.Sources) != 2 {
			t.Errorf("comparison = %+v", result)
		}
		execSeed(t, story.d, `DELETE FROM articles WHERE id = ?`, story.ids[1])
		if got := story.get(t); got.Comparison != nil {
			t.Errorf("one source left, but comparison = %+v", got.Comparison)
		}
	})
	t.Run("sources turn out to be copies", func(t *testing.T) {
		story := newComparisonStory(t, wireText, vergeText, arsText)
		story.llm.reply = reply([]string{st("Shared", ev(story.ids[0], "opened a formal inquiry on Monday"),
			ev(story.ids[1], "opened a formal inquiry on Monday"))}, nil, nil)
		story.generate(t)
		setSourceGroup(t, story.d, story.ids[1], story.ids[0], "reprint")
		story.group(t)
		if got := story.get(t); len(got.Comparison.Shared) != 0 {
			t.Errorf("shared = %+v, want none from one independent source", got.Comparison.Shared)
		}
	})
}

// waitSignalContext closes waiting once something waits on the context, which
// for a comparison means the request has joined a run.
type waitSignalContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *waitSignalContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestGenerateComparisonSharesOneRunAndOutlivesTheReader(t *testing.T) {
	story := newComparisonStory(t, wireText, vergeText, arsText)
	started, release := make(chan struct{}), make(chan struct{})
	story.llm.respond = func(int, string) (string, error) {
		close(started) // A second generation would panic here.
		<-release
		return story.usualReply(), nil
	}

	leaving, leave := context.WithCancel(context.Background())
	left := make(chan error, 1)
	go func() {
		_, err := story.service.GenerateClusterComparison(leaving, story.cluster)
		left <- err
	}()
	<-started
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled request err = %v", err)
	}

	type outcome struct {
		comparison *model.ClusterComparison
		err        error
	}
	results := make(chan outcome, 2)
	for range 2 {
		waiting := &waitSignalContext{Context: context.Background(), waiting: make(chan struct{})}
		go func() {
			comparison, err := story.service.GenerateClusterComparison(waiting, story.cluster)
			results <- outcome{comparison, err}
		}()
		<-waiting.waiting
	}
	close(release)
	for range 2 {
		if got := <-results; got.err != nil || got.comparison.Status != "ready" {
			t.Errorf("shared run = %+v, %v", got.comparison, got.err)
		}
	}
	if calls := story.llm.calls(); calls != 1 {
		t.Errorf("model calls = %d, want 1", calls)
	}
}

func TestAISettings(t *testing.T) {
	ctx := context.Background()
	settings := service.NewAISettingsService(db.NewTestDB(t))
	want := model.AISettings{CheckSingleSource: true, ComparisonTextLimit: 32000}
	if got, err := settings.GetAISettings(ctx); err != nil || got != want {
		t.Fatalf("defaults = %+v, %v; want %+v", got, err, want)
	}
	limit, off := 8000, false
	want = model.AISettings{CheckSingleSource: true, ComparisonTextLimit: 8000}
	if got, err := settings.UpdateAISettings(ctx, service.AISettingsPatch{ComparisonTextLimit: &limit}); err != nil || got != want {
		t.Errorf("limit only = %+v, %v; want %+v", got, err, want)
	}
	want.CheckSingleSource = false
	if got, err := settings.UpdateAISettings(ctx, service.AISettingsPatch{CheckSingleSource: &off}); err != nil || got != want {
		t.Errorf("check only = %+v, %v; want %+v", got, err, want)
	}
	on := true
	for _, bad := range []int{7999, 32001} {
		if _, err := settings.UpdateAISettings(ctx, service.AISettingsPatch{CheckSingleSource: &on, ComparisonTextLimit: &bad}); !errors.Is(err, service.ErrInvalidInput) {
			t.Errorf("limit %d err = %v, want ErrInvalidInput", bad, err)
		}
	}
	if got, _ := settings.GetAISettings(ctx); got != want {
		t.Errorf("rejected patch changed settings to %+v", got)
	}
}
