// Package rules compiles and evaluates deterministic pre-AI filter and routing
// rules applied when feed articles arrive.
package rules

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/obra/edition/internal/model"
)

const (
	ActionDropBeforeEmbed = "drop_before_embed"
	ActionAutoMarkRead    = "auto_mark_read"
	ActionAutoSave        = "auto_save"
	ActionAssignTopic     = "assign_topic"
)

// Candidate is the incoming article metadata evaluated against feed rules.
type Candidate struct {
	FeedID      int64
	Title       string
	URL         string
	Author      string
	ContentText string
}

// WordCount returns the whitespace-delimited word count of ContentText.
func (c Candidate) WordCount() int {
	return len(strings.Fields(c.ContentText))
}

// CompiledRule is a validated, regex-compiled FeedRule ready for evaluation.
type CompiledRule struct {
	Rule        model.FeedRule
	titleRe     *regexp.Regexp
	urlRe       *regexp.Regexp
	authorRe    *regexp.Regexp
}

// Outcome summarizes the combined actions of all matching rules for one article.
type Outcome struct {
	SkipAI         bool
	MarkRead       bool
	AutoSave       bool
	TopicIDs       []int64
	MatchedRuleIDs []int64
}

// Validate checks a rule's action, bounds, conditions, and regular expressions.
func Validate(r model.FeedRule) error {
	_, err := Compile(r)
	return err
}

// Compile validates and compiles r's regular expressions.
func Compile(r model.FeedRule) (*CompiledRule, error) {
	switch r.Action {
	case ActionDropBeforeEmbed, ActionAutoMarkRead, ActionAutoSave:
	case ActionAssignTopic:
		if r.ActionTopicID == nil || *r.ActionTopicID <= 0 {
			return nil, fmt.Errorf("action %q requires a positive action_topic_id", r.Action)
		}
	default:
		return nil, fmt.Errorf("unsupported action %q", r.Action)
	}
	if r.FeedID != nil && *r.FeedID <= 0 {
		return nil, fmt.Errorf("feed_id must be positive")
	}
	if r.MinWords < 0 || r.MaxWords < 0 {
		return nil, fmt.Errorf("min_words and max_words must not be negative")
	}
	if r.MaxWords > 0 && r.MaxWords < r.MinWords {
		return nil, fmt.Errorf("max_words must be >= min_words")
	}
	if r.TitleRegex == "" && r.URLRegex == "" && r.AuthorRegex == "" && r.MinWords == 0 && r.MaxWords == 0 {
		return nil, fmt.Errorf("rule must define at least one condition")
	}

	compiled := &CompiledRule{Rule: r}
	var err error
	if r.TitleRegex != "" {
		compiled.titleRe, err = regexp.Compile(r.TitleRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid title_regex: %w", err)
		}
	}
	if r.URLRegex != "" {
		compiled.urlRe, err = regexp.Compile(r.URLRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid url_regex: %w", err)
		}
	}
	if r.AuthorRegex != "" {
		compiled.authorRe, err = regexp.Compile(r.AuthorRegex)
		if err != nil {
			return nil, fmt.Errorf("invalid author_regex: %w", err)
		}
	}
	return compiled, nil
}

// Matches reports whether c satisfies the rule's scope and all configured
// conditions (logical AND).
func (cr *CompiledRule) Matches(c Candidate) bool {
	if cr.Rule.FeedID != nil && *cr.Rule.FeedID != c.FeedID {
		return false
	}
	if cr.titleRe != nil && !cr.titleRe.MatchString(c.Title) {
		return false
	}
	if cr.urlRe != nil && !cr.urlRe.MatchString(c.URL) {
		return false
	}
	if cr.authorRe != nil && !cr.authorRe.MatchString(c.Author) {
		return false
	}
	if cr.Rule.MinWords > 0 || cr.Rule.MaxWords > 0 {
		wc := c.WordCount()
		if cr.Rule.MinWords > 0 && wc < cr.Rule.MinWords {
			return false
		}
		if cr.Rule.MaxWords > 0 && wc > cr.Rule.MaxWords {
			return false
		}
	}
	return true
}

// Evaluate applies every matching rule in order and returns the composed
// ingestion outcome.
func Evaluate(compiled []*CompiledRule, c Candidate) Outcome {
	var out Outcome
	var seenTopics map[int64]struct{}
	for _, cr := range compiled {
		if !cr.Matches(c) {
			continue
		}
		out.MatchedRuleIDs = append(out.MatchedRuleIDs, cr.Rule.ID)
		switch cr.Rule.Action {
		case ActionDropBeforeEmbed:
			out.SkipAI = true
			out.MarkRead = true
		case ActionAutoMarkRead:
			out.MarkRead = true
		case ActionAutoSave:
			out.AutoSave = true
		case ActionAssignTopic:
			if cr.Rule.ActionTopicID != nil && *cr.Rule.ActionTopicID > 0 {
				tid := *cr.Rule.ActionTopicID
				if seenTopics == nil {
					seenTopics = make(map[int64]struct{})
				}
				if _, dup := seenTopics[tid]; !dup {
					seenTopics[tid] = struct{}{}
					out.TopicIDs = append(out.TopicIDs, tid)
				}
			}
		}
	}
	return out
}
