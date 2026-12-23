package clustering

import (
	"html"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/obra/edition/internal/feeds"
)

const (
	// sourceShingleWords is how many consecutive words form one compared run.
	sourceShingleWords = 3
	// sourceReprintContainment is the share of one article's word runs that
	// must appear in another before it can be a reprint.
	sourceReprintContainment = 0.6
	// sourceNearMissContainment is the lowest containment worth logging when
	// two articles are not matched.
	sourceNearMissContainment = 0.45
	// sourceMinWords is the least own text an article needs to be compared.
	sourceMinWords = 60
	// sourceLinkPostMaxWords is the own text a post must stay under to count
	// as a link post.
	sourceLinkPostMaxWords = 150
)

// Reasons an article shares a source group with the group's representative.
const (
	SourceReasonCanonicalURL = "canonical_url"
	SourceReasonSameFeed     = "same_feed"
	SourceReasonReprint      = "reprint"
	SourceReasonLinkPost     = "link_post"
)

// Conditions that decide whether a high containment is a reprint.
const (
	sourceConditionSimilarLength = "similar_length"
	sourceConditionLaterCopy     = "later_copy"
	sourceConditionSharedName    = "shared_name"
	sourceConditionOutletCredit  = "outlet_credit"
	sourceConditionLowOverlap    = "low_overlap"
	sourceConditionNoneMet       = "no_condition_met"
)

// sourceArticle is one cluster member as the grouping rule reads it.
type sourceArticle struct {
	id            int64
	feedID        int64
	feedTitle     string
	title         string
	author        string
	url           string
	canonicalURL  string
	linkedURLs    []string
	contentHTML   string
	contentText   string
	extractedHTML string
	publishedAt   time.Time
	// sharedFeed marks a feed that collects links to many outlets, such as
	// the social link feeds, so sharing it says nothing about the source.
	sharedFeed bool
	// saved marks an article whose linkedURLs may list every link on its
	// page. Saving a feed article used to store those over the feed's own.
	saved bool
	// version changes whenever the stored article does.
	version string
}

// sameFeed reports whether two articles come from one publisher's feed.
func sameFeed(a, b sourceArticle) bool {
	return a.feedID == b.feedID && !a.sharedFeed
}

// sourceText is an article's prepared text and byline.
type sourceText struct {
	ownWords  int
	postWords int
	shingles  map[uint64]struct{}
	names     []string
	outlet    string
}

// sourcePair is the reprint test's result for two members, by index. The
// article at copy is the possible reprint of the one at original.
type sourcePair struct {
	first, second  int
	firstInSecond  float64
	secondInFirst  float64
	reprint        bool
	merged         bool
	nearMiss       bool
	copy, original int
	condition      string
}

// sourceAssignment places one article in a source group. Reason is empty for
// the group's representative.
type sourceAssignment struct {
	articleID int64
	groupID   int64
	reason    string
}

// sourceGrouping is the outcome for one cluster.
type sourceGrouping struct {
	assignments []sourceAssignment
	independent int
	pairs       []sourcePair
	texts       []sourceText
}

// groupSources sorts a cluster's articles into source groups and counts the
// independent ones. When unsure it leaves articles apart: calling original
// reporting a copy is worse than missing a reprint. The result does not depend
// on the order of articles, which it sorts in place.
//
// Only a shared URL or shared text joins groups together. A link post joins
// one group without connecting it to another it also links to, and a feed
// connects two groups only when it published the representative of both.
// Otherwise a linkblog that covers two outlets' separate reports would make
// them look like one.
func groupSources(articles []sourceArticle) sourceGrouping {
	slices.SortFunc(articles, func(a, b sourceArticle) int {
		if c := a.publishedAt.Compare(b.publishedAt); c != 0 {
			return c
		}
		return int(a.id - b.id)
	})
	n := len(articles)
	texts := make([]sourceText, n)
	for i := range articles {
		texts[i] = prepareSourceText(articles[i])
	}

	// Members are sorted earliest first, so the lowest index in a set is its
	// representative.
	parent := make([]int, n)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(i int) int {
		if parent[i] != i {
			parent[i] = find(parent[i])
		}
		return parent[i]
	}
	union := func(a, b int) {
		ra, rb := find(a), find(b)
		if ra > rb {
			ra, rb = rb, ra
		}
		parent[rb] = ra
	}

	canonical := make([]string, n)
	for i := range articles {
		canonical[i] = storySpecificURL(articles[i].canonicalURL)
	}
	linkTarget := make([]int, n)
	for i := range articles {
		linkTarget[i] = sourceLinkTarget(articles, texts, i, sourceLinkPostMaxWords)
	}

	result := sourceGrouping{texts: texts}
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if canonical[i] != "" && canonical[i] == canonical[j] {
				union(i, j)
			}
			pair := compareSources(articles, texts, i, j)
			// A link post repeats the article it links to, so its text is
			// never evidence that two other articles match.
			if pair.reprint && linkTarget[i] < 0 && linkTarget[j] < 0 {
				pair.merged = true
				union(i, j)
			}
			result.pairs = append(result.pairs, pair)
		}
	}

	linked := make([]bool, n)
	for i := range articles {
		if linkTarget[i] < 0 || find(i) != i || sourceSetSize(parent, find, i) > 1 {
			continue
		}
		linked[i] = true
	}
	// Two posts can link to each other. Let the earliest of a circle stand on
	// its own so the others have an article to join.
	for i := range articles {
		at := i
		for hops := 0; linked[at] && hops < n; hops++ {
			if at = linkTarget[at]; at == i {
				linked[i] = false
			}
		}
	}
	// Representatives of the same feed are one source. Link posts attach
	// afterwards, so they never decide this.
	byFeed := make(map[int64]int, n)
	for i := range articles {
		if linked[i] || find(i) != i || articles[i].sharedFeed {
			continue
		}
		if first, ok := byFeed[articles[i].feedID]; ok {
			union(first, i)
		} else {
			byFeed[articles[i].feedID] = i
		}
	}

	groupOf := make([]int, n)
	for i := range articles {
		at := i
		for linked[at] {
			at = linkTarget[at]
		}
		groupOf[i] = find(at)
	}

	// Groups with no article outside one shared feed count as one source, the
	// same as the story's plain source count, so the two can be compared.
	type countedSource struct {
		representative int
		sharedFeedID   int64
	}
	onlyShared := make(map[int]bool, n)
	for i := range articles {
		if shared, seen := onlyShared[groupOf[i]]; !seen || shared {
			onlyShared[groupOf[i]] = articles[i].sharedFeed && articles[i].feedID == articles[groupOf[i]].feedID
		}
	}
	sources := make(map[countedSource]struct{}, n)
	result.assignments = make([]sourceAssignment, n)
	for i := range articles {
		representative := groupOf[i]
		if onlyShared[representative] {
			sources[countedSource{representative: -1, sharedFeedID: articles[representative].feedID}] = struct{}{}
		} else {
			sources[countedSource{representative: representative}] = struct{}{}
		}
		assignment := sourceAssignment{articleID: articles[i].id, groupID: articles[representative].id}
		switch {
		case i == representative:
		case linked[i]:
			assignment.reason = SourceReasonLinkPost
		case sameFeed(articles[i], articles[representative]):
			assignment.reason = SourceReasonSameFeed
		case canonical[i] != "" && canonical[i] == canonical[representative]:
			assignment.reason = SourceReasonCanonicalURL
		default:
			assignment.reason = SourceReasonReprint
		}
		result.assignments[i] = assignment
	}
	result.independent = len(sources)
	return result
}

func sourceSetSize(parent []int, find func(int) int, root int) int {
	size := 0
	for i := range parent {
		if find(i) == root {
			size++
		}
	}
	return size
}

// sourceLinkTarget returns the index of the earliest other member that post i
// links to when i has fewer than maxWords of its own, or -1. Only the post
// itself is counted: for a short post, Edition's extracted text comes from the
// page it links to.
func sourceLinkTarget(articles []sourceArticle, texts []sourceText, i, maxWords int) int {
	linkedURLs := articles[i].linkedURLs
	if articles[i].saved {
		linkedURLs = feeds.ExtractLinkedURLs(articles[i].url, articles[i].contentHTML)
	}
	if texts[i].postWords >= maxWords || len(linkedURLs) == 0 {
		return -1
	}
	links := make(map[string]struct{}, len(linkedURLs))
	for _, raw := range linkedURLs {
		if link := storySpecificURL(raw); link != "" {
			links[link] = struct{}{}
			links[feeds.CanonicalizeURL(link)] = struct{}{}
		}
	}
	for j := range articles {
		if j == i || sameFeed(articles[i], articles[j]) {
			continue
		}
		for _, raw := range []string{articles[j].url, articles[j].canonicalURL} {
			if target := storySpecificURL(raw); target != "" {
				if _, ok := links[target]; ok {
					return j
				}
			}
		}
	}
	return -1
}

// compareSources runs the reprint test on two members in both directions.
func compareSources(articles []sourceArticle, texts []sourceText, i, j int) sourcePair {
	pair := sourcePair{first: i, second: j, copy: j, original: i}
	a, b := texts[i], texts[j]
	if a.ownWords < sourceMinWords || b.ownWords < sourceMinWords {
		return pair
	}
	shared := sharedShingles(a.shingles, b.shingles)
	pair.firstInSecond = float64(shared) / float64(len(a.shingles))
	pair.secondInFirst = float64(shared) / float64(len(b.shingles))

	// Name the later article as the copy when both directions qualify.
	directions := []struct {
		copy, original int
		containment    float64
	}{
		{j, i, pair.secondInFirst},
		{i, j, pair.firstInSecond},
	}
	for _, d := range directions {
		if d.containment < sourceReprintContainment {
			continue
		}
		condition := reprintCondition(articles, texts, d.copy, d.original)
		if condition == "" {
			continue
		}
		pair.reprint = true
		pair.copy, pair.original, pair.condition = d.copy, d.original, condition
		return pair
	}
	best := max(pair.firstInSecond, pair.secondInFirst)
	if best < sourceNearMissContainment {
		return pair
	}
	pair.nearMiss = true
	if pair.firstInSecond > pair.secondInFirst {
		pair.copy, pair.original = i, j
	}
	pair.condition = sourceConditionLowOverlap
	if best >= sourceReprintContainment {
		pair.condition = sourceConditionNoneMet
	}
	return pair
}

// reprintCondition returns the evidence, beyond shared text, that c copies o,
// or an empty string when there is none. Without it a wire story quoted in
// full by a later analysis would look like a copy of the analysis.
func reprintCondition(articles []sourceArticle, texts []sourceText, c, o int) string {
	switch {
	case texts[c].ownWords*2 >= texts[o].ownWords:
		return sourceConditionSimilarLength
	case articles[c].publishedAt.After(articles[o].publishedAt):
		return sourceConditionLaterCopy
	case creditsOutlet(texts[c], texts[o]) || creditsOutlet(texts[o], texts[c]):
		return sourceConditionOutletCredit
	case sharesName(texts[c], texts[o]):
		return sourceConditionSharedName
	}
	return ""
}

func creditsOutlet(from, to sourceText) bool {
	return to.outlet != "" && slices.Contains(from.names, to.outlet)
}

func sharesName(a, b sourceText) bool {
	for _, name := range a.names {
		if isPersonalName(name) && slices.Contains(b.names, name) {
			return true
		}
	}
	return false
}

func sharedShingles(a, b map[uint64]struct{}) int {
	if len(a) > len(b) {
		a, b = b, a
	}
	shared := 0
	for hash := range a {
		if _, ok := b[hash]; ok {
			shared++
		}
	}
	return shared
}

// prepareSourceText strips quotations and splits the rest into words, choosing
// between feed content and extracted text the way storyBestBody does.
func prepareSourceText(article sourceArticle) sourceText {
	post := sourceWords(feeds.PlainTextWithoutQuotes(sourceFeedHTML(article)))
	own := sourceWords(feeds.PlainTextWithoutQuotes(sourceBodyHTML(article)))
	return sourceText{
		ownWords:  len(own),
		postWords: len(post),
		shingles:  sourceShingles(own),
		names:     bylineNames(article.author),
		outlet:    outletName(article.feedTitle),
	}
}

// sourceFeedHTML is the content the feed sent. Articles found through social
// links have only plain text.
func sourceFeedHTML(article sourceArticle) string {
	if article.contentHTML == "" {
		return html.EscapeString(article.contentText)
	}
	return article.contentHTML
}

// sourceBodyHTML is the feed content, followed by the extracted page when the
// feed content is short. A post with links is judged on its feed content
// alone: Edition fetches the page it links to, so two outlets citing the same
// press release would otherwise look like copies of each other.
func sourceBodyHTML(article sourceArticle) string {
	if len(article.linkedURLs) > 0 ||
		utf8.RuneCountInString(strings.TrimSpace(article.contentText)) >= storyShortBodyRunes {
		return sourceFeedHTML(article)
	}
	return sourceFeedHTML(article) + "\n" + article.extractedHTML
}

// sourceWords lowercases text and splits it on everything but letters and
// digits. Apostrophes are dropped rather than split on, so curly and straight
// ones compare equal.
func sourceWords(text string) []string {
	text = strings.NewReplacer("'", "", "’", "", "‘", "").Replace(strings.ToLower(text))
	return strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}

// sourceShingles hashes every run of sourceShingleWords consecutive words.
func sourceShingles(words []string) map[uint64]struct{} {
	const (
		offset = 14695981039346656037
		prime  = 1099511628211
	)
	if len(words) < sourceShingleWords {
		return nil
	}
	shingles := make(map[uint64]struct{}, len(words))
	for i := 0; i+sourceShingleWords <= len(words); i++ {
		hash := uint64(offset)
		for _, word := range words[i : i+sourceShingleWords] {
			for k := 0; k < len(word); k++ {
				hash = (hash ^ uint64(word[k])) * prime
			}
			hash = (hash ^ 0xff) * prime
		}
		shingles[hash] = struct{}{}
	}
	return shingles
}

var (
	bylineSeparator  = regexp.MustCompile(`(?i)[,;&]|\s(?:and|with|for)\s`)
	outletDecoration = regexp.MustCompile(`\s[-–—|]\s|:\s`)
)

// genericBylines are labels that say nothing about who wrote an article.
var genericBylines = map[string]struct{}{
	"staff": {}, "staff writer": {}, "staff writers": {}, "staff reporter": {},
	"editor": {}, "editors": {}, "the editors": {}, "editorial": {}, "editorial team": {},
	"editorial staff": {}, "newsroom": {}, "news desk": {}, "news staff": {},
	"admin": {}, "administrator": {}, "author": {}, "guest author": {},
	"guest contributor": {}, "contributor": {}, "contributors": {}, "unknown": {},
	"anonymous": {},
}

// bylineNames splits a byline into normalized names, leaving out generic ones.
func bylineNames(author string) []string {
	var names []string
	for _, part := range bylineSeparator.Split(author, -1) {
		name := normalizeName(part)
		name = strings.TrimPrefix(name, "by ")
		if name == "" {
			continue
		}
		if _, generic := genericBylines[name]; generic {
			continue
		}
		names = append(names, strings.TrimPrefix(name, "the "))
	}
	return names
}

// isPersonalName reports whether a normalized name is distinctive enough for
// two bylines sharing it to mean something.
func isPersonalName(name string) bool {
	return strings.Contains(name, " ") || utf8.RuneCountInString(name) >= 6
}

// outletName reduces a feed title such as "Ars Technica - All content" to the
// outlet's normalized name.
func outletName(feedTitle string) string {
	if at := outletDecoration.FindStringIndex(feedTitle); at != nil && at[0] > 0 {
		feedTitle = feedTitle[:at[0]]
	}
	return strings.TrimPrefix(normalizeName(feedTitle), "the ")
}

func normalizeName(name string) string {
	return strings.Join(sourceWords(name), " ")
}
