package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/feeds"
	"github.com/obra/edition/internal/model"
)

// sourceRegrouper groups a story's sources that are not grouped yet.
type sourceRegrouper interface {
	RecomputeCluster(ctx context.Context, clusterID int64) error
}

// ComparisonService describes how a story's sources relate to each other and
// compares their facts. Only GenerateClusterComparison calls an AI model, so
// opening a comparison can never cost anything.
type ComparisonService struct {
	db      *db.DB
	ai      ComparisonAI
	grouper sourceRegrouper

	// base ends when Shutdown is called, which stops every run.
	base context.Context
	stop context.CancelFunc
	wg   sync.WaitGroup

	mu      sync.Mutex
	runs    map[int64]*comparisonRun
	stopped bool
}

// NewComparisonService returns a ComparisonService backed by d. It cannot
// generate comparisons until WithAI gives it a model.
func NewComparisonService(d *db.DB) *ComparisonService {
	base, stop := context.WithCancel(context.Background())
	return &ComparisonService{db: d, base: base, stop: stop, runs: make(map[int64]*comparisonRun)}
}

// WithAI lets the service generate comparisons.
func (s *ComparisonService) WithAI(ai ComparisonAI) *ComparisonService {
	s.ai = ai
	return s
}

// WithSourceGroups lets the service group sources before comparing them.
func (s *ComparisonService) WithSourceGroups(grouper sourceRegrouper) *ComparisonService {
	s.grouper = grouper
	return s
}

type comparisonMember struct {
	articleID   int64
	feedID      int64
	feedTitle   string
	groupID     *int64
	reason      string
	title       string
	publishedAt time.Time
	// text is the longest text known to be the article's own.
	text     string
	fullText bool
}

// GetClusterComparison returns a cluster's source groups, earliest first,
// whether Edition holds each group's full text, and the stored AI comparison.
func (s *ComparisonService) GetClusterComparison(ctx context.Context, clusterID int64) (*model.ClusterComparison, error) {
	comparison, members, err := s.sources(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	comparison.AIAvailable = s.ai.LLM != nil
	if len(comparison.Groups) >= 2 {
		if err := s.attachStored(ctx, comparison, members); err != nil {
			return nil, err
		}
	}
	return comparison, nil
}

// sources builds a comparison from a cluster's current articles alone.
func (s *ComparisonService) sources(ctx context.Context, clusterID int64) (*model.ClusterComparison, []comparisonMember, error) {
	comparison := &model.ClusterComparison{
		ClusterID: clusterID,
		Status:    model.ComparisonStatusNone,
		Groups:    []model.ComparisonGroup{},
	}
	err := s.db.QueryRow(ctx, `SELECT independent_source_count FROM story_clusters WHERE id = ?`,
		clusterID).Scan(&comparison.IndependentSourceCount)
	if errors.Is(err, db.ErrNoRows) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, fmt.Errorf("load cluster %d for comparison: %w", clusterID, err)
	}

	members, err := s.comparisonMembers(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	present := make(map[int64]bool, len(members))
	for _, member := range members {
		present[member.articleID] = true
	}

	// Members arrive earliest first, so groups do too.
	indexes := make(map[int64]int, len(members))
	allGrouped := true
	for _, member := range members {
		groupID := member.articleID
		if member.groupID == nil {
			allGrouped = false
		} else {
			groupID = *member.groupID
		}
		index, seen := indexes[groupID]
		if !seen {
			index = len(comparison.Groups)
			indexes[groupID] = index
			representative := groupID
			if !present[groupID] {
				representative = member.articleID
			}
			comparison.Groups = append(comparison.Groups, model.ComparisonGroup{
				ArticleID:   representative,
				ReprintIDs:  []int64{},
				LinkPostIDs: []int64{},
				SameFeedIDs: []int64{},
				Text:        model.ComparisonTextPartial,
			})
		}
		group := &comparison.Groups[index]
		// A link post's page text belongs to the article it points at.
		if member.fullText && member.reason != clustering.SourceReasonLinkPost {
			group.Text = model.ComparisonTextFull
		}
		if member.articleID == group.ArticleID {
			continue
		}
		switch member.reason {
		case clustering.SourceReasonLinkPost:
			group.LinkPostIDs = append(group.LinkPostIDs, member.articleID)
		case clustering.SourceReasonSameFeed:
			group.SameFeedIDs = append(group.SameFeedIDs, member.articleID)
		default:
			group.ReprintIDs = append(group.ReprintIDs, member.articleID)
		}
	}

	if allGrouped {
		comparison.Groups = mergeSharedFeedGroups(comparison.Groups, members)
	}

	if !allGrouped {
		// The stored count describes an earlier set of articles or text.
		comparison.IndependentSourceCount = nil
	} else if len(members) > 1 && len(comparison.Groups) == 1 {
		comparison.Status = model.ComparisonStatusSameText
	}
	return comparison, members, nil
}

// mergeSharedFeedGroups joins groups whose articles all come from the same
// feed. Grouping keeps unrelated links from one social feed apart but counts
// them as one source, and the list has to agree with that count.
func mergeSharedFeedGroups(groups []model.ComparisonGroup, members []comparisonMember) []model.ComparisonGroup {
	feedOf := make(map[int64]int64, len(members))
	for _, member := range members {
		feedOf[member.articleID] = member.feedID
	}
	merged := make([]model.ComparisonGroup, 0, len(groups))
	byFeed := make(map[int64]int, len(groups))
	for _, group := range groups {
		feedID := feedOf[group.ArticleID]
		related := slices.Concat(group.ReprintIDs, group.SameFeedIDs, group.LinkPostIDs)
		if slices.ContainsFunc(related, func(id int64) bool { return feedOf[id] != feedID }) {
			merged = append(merged, group)
			continue
		}
		index, seen := byFeed[feedID]
		if !seen {
			byFeed[feedID] = len(merged)
			merged = append(merged, group)
			continue
		}
		first := &merged[index]
		first.SameFeedIDs = append(append(first.SameFeedIDs, group.ArticleID), related...)
		if group.Text == model.ComparisonTextFull {
			first.Text = model.ComparisonTextFull
		}
	}
	return merged
}

// comparisonMembers lists a cluster's articles, earliest first. An article
// has full text when its feed sent enough to read on its own or Edition
// fetched its page. For a feed post with links Edition usually fetched the
// page it links to instead, so that text does not count. Saved pages always
// hold their own text.
func (s *ComparisonService) comparisonMembers(ctx context.Context, clusterID int64) ([]comparisonMember, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.id, a.feed_id, `+feedTitleColumn+`,
			sca.source_group_id, COALESCE(sca.source_group_reason, ''),
			a.title, a.published_at,
			CASE WHEN f.kind = 'manual'
				OR NOT EXISTS (SELECT 1 FROM json_each(a.linked_urls) WHERE value != '')
			THEN COALESCE(a.extracted_text, '') ELSE '' END,
			COALESCE(a.content_text, '')
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		JOIN feeds f ON f.id = a.feed_id
		WHERE sca.cluster_id = ?
		ORDER BY a.published_at, a.id`, clusterID)
	if err != nil {
		return nil, fmt.Errorf("load comparison sources of cluster %d: %w", clusterID, err)
	}
	defer rows.Close()
	var members []comparisonMember
	for rows.Next() {
		var member comparisonMember
		var pageText, feedText string
		if err := rows.Scan(&member.articleID, &member.feedID, &member.feedTitle, &member.groupID,
			&member.reason, &member.title, db.ScanTime(&member.publishedAt), &pageText, &feedText); err != nil {
			return nil, fmt.Errorf("scan comparison source of cluster %d: %w", clusterID, err)
		}
		pageText, feedText = strings.TrimSpace(pageText), strings.TrimSpace(feedText)
		member.fullText = pageText != "" || !feeds.ShouldHydrateText(feedText)
		member.text = feedText
		if utf8.RuneCountInString(pageText) > utf8.RuneCountInString(feedText) {
			member.text = pageText
		}
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read comparison sources of cluster %d: %w", clusterID, err)
	}
	return members, nil
}
