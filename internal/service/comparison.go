package service

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/obra/edition/internal/clustering"
	"github.com/obra/edition/internal/db"
	"github.com/obra/edition/internal/model"
)

// comparisonFullTextRunes is how long a feed's own text must be to count as
// the article rather than a summary when the page itself could not be read.
const comparisonFullTextRunes = 1000

// ComparisonService describes how a story's sources relate to each other. It
// has no AI client, so opening a comparison can never cost anything.
type ComparisonService struct {
	db *db.DB
}

// NewComparisonService returns a ComparisonService backed by d.
func NewComparisonService(d *db.DB) *ComparisonService {
	return &ComparisonService{db: d}
}

type comparisonMember struct {
	articleID int64
	groupID   *int64
	reason    string
	fullText  bool
}

// GetClusterComparison returns a cluster's source groups, earliest first, and
// whether Edition holds each group's full text.
func (s *ComparisonService) GetClusterComparison(ctx context.Context, clusterID int64) (*model.ClusterComparison, error) {
	comparison := &model.ClusterComparison{
		ClusterID: clusterID,
		Status:    model.ComparisonStatusNone,
		Groups:    []model.ComparisonGroup{},
	}
	err := s.db.QueryRow(ctx, `SELECT independent_source_count FROM story_clusters WHERE id = ?`,
		clusterID).Scan(&comparison.IndependentSourceCount)
	if errors.Is(err, db.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("load cluster %d for comparison: %w", clusterID, err)
	}

	members, err := s.comparisonMembers(ctx, clusterID)
	if err != nil {
		return nil, err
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

	if !allGrouped {
		// The stored count describes an earlier set of articles or text.
		comparison.IndependentSourceCount = nil
	} else if len(members) > 1 && len(comparison.Groups) == 1 {
		comparison.Status = model.ComparisonStatusSameText
	}
	return comparison, nil
}

func (s *ComparisonService) comparisonMembers(ctx context.Context, clusterID int64) ([]comparisonMember, error) {
	rows, err := s.db.Query(ctx, `
		SELECT a.id, sca.source_group_id, COALESCE(sca.source_group_reason, ''),
			trim(COALESCE(a.extracted_text, '')) != '',
			substr(trim(COALESCE(a.content_text, '')), 1, ?)
		FROM story_cluster_articles sca
		JOIN articles a ON a.id = sca.article_id
		WHERE sca.cluster_id = ?
		ORDER BY a.published_at, a.id`, comparisonFullTextRunes, clusterID)
	if err != nil {
		return nil, fmt.Errorf("load comparison sources of cluster %d: %w", clusterID, err)
	}
	defer rows.Close()
	var members []comparisonMember
	for rows.Next() {
		var member comparisonMember
		var feedText string
		if err := rows.Scan(&member.articleID, &member.groupID, &member.reason,
			&member.fullText, &feedText); err != nil {
			return nil, fmt.Errorf("scan comparison source of cluster %d: %w", clusterID, err)
		}
		member.fullText = member.fullText || utf8.RuneCountInString(feedText) >= comparisonFullTextRunes
		members = append(members, member)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read comparison sources of cluster %d: %w", clusterID, err)
	}
	return members, nil
}
