package rules

import (
	"testing"

	"github.com/obra/edition/internal/model"
)

func TestValidateAndEvaluate(t *testing.T) {
	feedID := int64(10)
	topicID := int64(42)

	drop, err := Compile(model.FeedRule{
		ID: 1, Name: "Skip sponsors", TitleRegex: `(?i)\bsponsor(ed)?\b`, Action: ActionDropBeforeEmbed,
	})
	if err != nil {
		t.Fatalf("compile drop: %v", err)
	}
	assign, err := Compile(model.FeedRule{
		ID: 2, Name: "Longreads", FeedID: &feedID, MinWords: 5, Action: ActionAssignTopic, ActionTopicID: &topicID,
	})
	if err != nil {
		t.Fatalf("compile assign: %v", err)
	}
	save, err := Compile(model.FeedRule{
		ID: 3, Name: "Save deep dive", URLRegex: `/deep-dive/`, AuthorRegex: `Alice`, Action: ActionAutoSave,
	})
	if err != nil {
		t.Fatalf("compile save: %v", err)
	}

	out := Evaluate([]*CompiledRule{drop, assign, save}, Candidate{
		FeedID:      10,
		Title:       "Sponsored deep dive",
		URL:         "https://example.com/deep-dive/ai",
		Author:      "Alice Smith",
		ContentText: "one two three four five six",
	})
	if !out.SkipAI || !out.MarkRead || !out.AutoSave {
		t.Fatalf("unexpected flags: %+v", out)
	}
	if len(out.TopicIDs) != 1 || out.TopicIDs[0] != 42 {
		t.Fatalf("unexpected TopicIDs: %+v", out.TopicIDs)
	}
	if len(out.MatchedRuleIDs) != 3 {
		t.Fatalf("unexpected MatchedRuleIDs: %+v", out.MatchedRuleIDs)
	}

	// Wrong feed should not match feed-scoped rule.
	other := Evaluate([]*CompiledRule{assign}, Candidate{
		FeedID: 99, Title: "Long post", ContentText: "one two three four five six",
	})
	if len(other.TopicIDs) != 0 {
		t.Fatalf("expected no match for different feed, got %+v", other)
	}

	// Validation rejections.
	if err := Validate(model.FeedRule{Action: ActionAutoMarkRead}); err == nil {
		t.Fatal("expected error for rule without conditions")
	}
	if err := Validate(model.FeedRule{TitleRegex: "[bad", Action: ActionAutoMarkRead}); err == nil {
		t.Fatal("expected error for invalid regex")
	}
	if err := Validate(model.FeedRule{TitleRegex: "x", Action: ActionAssignTopic}); err == nil {
		t.Fatal("expected error for assign_topic without topic id")
	}
	if err := Validate(model.FeedRule{MinWords: 10, MaxWords: 5, Action: ActionAutoMarkRead}); err == nil {
		t.Fatal("expected error for max_words < min_words")
	}
}
