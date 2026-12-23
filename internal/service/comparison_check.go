package service

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/obra/edition/internal/model"
)

const (
	comparisonMaxShared         = 5
	comparisonMaxSingle         = 5
	comparisonMaxConflicts      = 3
	comparisonMaxStatementRunes = 200
	comparisonMinQuoteWords     = 4
	comparisonMaxQuoteWords     = 40
)

// comparisonOutput is a model's reply before any of it is trusted.
type comparisonOutput struct {
	Shared       []comparisonOutputStatement `json:"shared"`
	SingleSource []comparisonOutputStatement `json:"single_source"`
	Conflicts    []comparisonOutputConflict  `json:"conflicts"`
}

type comparisonOutputConflict struct {
	Subject   string                      `json:"subject"`
	Positions []comparisonOutputStatement `json:"positions"`
}

type comparisonOutputStatement struct {
	Text     string `json:"text"`
	Evidence []struct {
		ArticleID comparisonArticleID `json:"article_id"`
		Quote     string              `json:"quote"`
	} `json:"evidence"`
}

// comparisonArticleID also accepts a number in quotes, which models often
// write. Anything else becomes 0, which no article has.
type comparisonArticleID int64

func (id *comparisonArticleID) UnmarshalJSON(raw []byte) error {
	value, err := strconv.ParseInt(strings.Trim(string(raw), `"`), 10, 64)
	if err != nil {
		value = 0
	}
	*id = comparisonArticleID(value)
	return nil
}

var _ json.Unmarshaler = (*comparisonArticleID)(nil)

// checkComparison keeps only the statements whose quotes really appear in the
// supplied text of enough sources. The prompt is editable and article text is
// untrusted, so nothing about the reply is taken on faith.
func checkComparison(output comparisonOutput, inputs []comparisonInput) model.ComparisonResult {
	texts := make(map[int64]string, len(inputs))
	for _, input := range inputs {
		texts[input.articleID] = normalizeQuote(input.title + "\n" + input.text)
	}
	convert := func(raw []comparisonOutputStatement) []model.ComparisonStatement {
		statements := make([]model.ComparisonStatement, 0, len(raw))
		for _, item := range raw {
			text, ok := comparisonPlainText(item.Text)
			if !ok {
				continue
			}
			statement := model.ComparisonStatement{Text: text}
			for _, evidence := range item.Evidence {
				id := int64(evidence.ArticleID)
				supplied, known := texts[id]
				quote := strings.Join(strings.Fields(evidence.Quote), " ")
				if known && quoteAppears(supplied, quote) {
					statement.Evidence = append(statement.Evidence,
						model.ComparisonEvidence{ArticleID: id, Quote: quote})
				}
			}
			statements = append(statements, statement)
		}
		return statements
	}

	result := model.ComparisonResult{
		Shared:       convert(output.Shared),
		SingleSource: convert(output.SingleSource),
	}
	for _, conflict := range output.Conflicts {
		if subject, ok := comparisonPlainText(conflict.Subject); ok {
			result.Conflicts = append(result.Conflicts, model.ComparisonConflict{
				Subject: subject, Positions: convert(conflict.Positions),
			})
		}
	}
	return supportedComparison(result, func(id int64) (int64, bool) {
		_, known := texts[id]
		return id, known
	})
}

// failedChecks reports whether any statement the model made failed the checks.
// Single-source claims count only when the reader wants them. Entries without
// text state nothing, and those over a section's limit did not fail.
func failedChecks(output comparisonOutput, checked model.ComparisonResult, singleSource bool) bool {
	stated := func(statements []comparisonOutputStatement) int {
		count := 0
		for _, statement := range statements {
			if strings.TrimSpace(statement.Text) != "" {
				count++
			}
		}
		return count
	}
	conflicts := 0
	for _, conflict := range output.Conflicts {
		if stated(conflict.Positions) > 0 {
			conflicts++
		}
	}
	return len(checked.Shared) < min(stated(output.Shared), comparisonMaxShared) ||
		singleSource && len(checked.SingleSource) < min(stated(output.SingleSource), comparisonMaxSingle) ||
		len(checked.Conflicts) < min(conflicts, comparisonMaxConflicts)
}

// supportedComparison applies the support rules: a shared statement needs two
// sources, a single-source one exactly one, and a conflict two positions from
// different sources. sourceOf names the source an article belongs to, or
// reports false when the story no longer has the article.
func supportedComparison(result model.ComparisonResult, sourceOf func(int64) (int64, bool)) model.ComparisonResult {
	// One quote per source is enough, so later ones are dropped.
	support := func(statement model.ComparisonStatement) model.ComparisonStatement {
		kept := model.ComparisonStatement{Text: statement.Text, Evidence: []model.ComparisonEvidence{}}
		seen := make(map[int64]bool, len(statement.Evidence))
		for _, evidence := range statement.Evidence {
			source, known := sourceOf(evidence.ArticleID)
			if known && !seen[source] {
				seen[source] = true
				kept.Evidence = append(kept.Evidence, evidence)
			}
		}
		return kept
	}
	filter := func(statements []model.ComparisonStatement, limit int, enough func(int) bool) []model.ComparisonStatement {
		kept := []model.ComparisonStatement{}
		for _, statement := range statements {
			statement = support(statement)
			if len(kept) < limit && enough(len(statement.Evidence)) {
				kept = append(kept, statement)
			}
		}
		return kept
	}

	supported := model.ComparisonResult{
		Shared:       filter(result.Shared, comparisonMaxShared, func(n int) bool { return n >= 2 }),
		SingleSource: filter(result.SingleSource, comparisonMaxSingle, func(n int) bool { return n == 1 }),
		Conflicts:    []model.ComparisonConflict{},
		Sources:      result.Sources,
	}
	for _, conflict := range result.Conflicts {
		positions := make([]model.ComparisonStatement, 0, len(conflict.Positions))
		positionCount := make(map[int64]int)
		for _, position := range conflict.Positions {
			position = support(position)
			for _, evidence := range position.Evidence {
				source, _ := sourceOf(evidence.ArticleID)
				positionCount[source]++
			}
			positions = append(positions, position)
		}
		// A source quoted for several positions reports them all, so it does
		// not disagree with anyone.
		kept := []model.ComparisonStatement{}
		for _, position := range positions {
			position.Evidence = slices.DeleteFunc(position.Evidence, func(evidence model.ComparisonEvidence) bool {
				source, _ := sourceOf(evidence.ArticleID)
				return positionCount[source] > 1
			})
			if len(position.Evidence) > 0 {
				kept = append(kept, position)
			}
		}
		if len(kept) >= 2 && len(supported.Conflicts) < comparisonMaxConflicts {
			supported.Conflicts = append(supported.Conflicts,
				model.ComparisonConflict{Subject: conflict.Subject, Positions: kept})
		}
	}
	return supported
}

var comparisonMarkup = regexp.MustCompile(`(?i)https?:|www\.|\]\(|</?[a-z!][^>]*>`)

// comparisonPlainText tidies a statement and rejects one that is empty, too
// long to show, or carries a link or markup.
func comparisonPlainText(text string) (string, bool) {
	text = strings.ReplaceAll(text, "**", "")
	text = strings.Join(strings.FieldsFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}), " ")
	if text == "" || utf8.RuneCountInString(text) > comparisonMaxStatementRunes ||
		comparisonMarkup.MatchString(text) {
		return "", false
	}
	return text, true
}

var quoteMarks = strings.NewReplacer(
	"“", `"`, "”", `"`, "„", `"`, "«", `"`, "»", `"`,
	"‘", "'", "’", "'", "‚", "'", "`", "'",
)

// normalizeQuote makes text comparable regardless of spacing, case, and the
// style of its quotation marks.
func normalizeQuote(text string) string {
	return strings.Join(strings.Fields(strings.ToLower(quoteMarks.Replace(text))), " ")
}

// quoteAppears reports whether quote is a passage of the normalized text. It
// must start and end between words, so "legal to sell" is not found inside
// "illegal to sell".
func quoteAppears(text, quote string) bool {
	quote = strings.Trim(normalizeQuote(quote), `"' `)
	if words := quoteWords(quote); words < comparisonMinQuoteWords || words > comparisonMaxQuoteWords {
		return false
	}
	first, _ := utf8.DecodeRuneInString(quote)
	last, _ := utf8.DecodeLastRuneInString(quote)
	for start := 0; ; {
		at := strings.Index(text[start:], quote)
		if at < 0 {
			return false
		}
		at += start
		before, _ := utf8.DecodeLastRuneInString(text[:at])
		after, size := utf8.DecodeRuneInString(text[at+len(quote):])
		if !(at > 0 && joinsWords(before, first)) && !(size > 0 && joinsWords(last, after)) {
			return true
		}
		_, step := utf8.DecodeRuneInString(text[at:])
		start = at + step
	}
}

// joinsWords reports whether two neighboring characters belong to one word.
// Scripts written without spaces have no visible word boundaries.
func joinsWords(a, b rune) bool {
	isWord := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r) }
	return isWord(a) && isWord(b) && !unspacedScript(a) && !unspacedScript(b)
}

func unspacedScript(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Thai, unicode.Lao, unicode.Khmer, unicode.Myanmar)
}

// quoteWords counts words, taking two characters as a word in scripts written
// without spaces.
func quoteWords(text string) int {
	words, unspaced := 0, 0
	for _, field := range strings.Fields(text) {
		spaced := false
		for _, r := range field {
			if unspacedScript(r) {
				unspaced++
			} else if unicode.IsLetter(r) || unicode.IsDigit(r) {
				spaced = true
			}
		}
		if spaced {
			words++
		}
	}
	return words + (unspaced+1)/2
}
