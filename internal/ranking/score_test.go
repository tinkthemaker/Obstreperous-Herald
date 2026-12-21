package ranking

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type rankScoreFixture struct {
	Name                string  `json:"name"`
	Affinity            float64 `json:"affinity"`
	AgeHours            float64 `json:"age_hours"`
	DistinctFeedCount   int     `json:"distinct_feed_count"`
	FollowedSharerCount int     `json:"followed_sharer_count"`
	Expected            float64 `json:"expected"`
}

func TestRankScoreSharedFixtures(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "scores.json"))
	if err != nil {
		t.Fatalf("read testdata/scores.json: %v", err)
	}
	var cases []rankScoreFixture
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("unmarshal testdata/scores.json: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("testdata/scores.json is empty")
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	ranker := NewRanker(nil, "", -0.35)

	for _, tc := range cases {
		t.Run(tc.Name, func(t *testing.T) {
			got := RankScore(tc.Affinity, tc.AgeHours, tc.DistinctFeedCount, tc.FollowedSharerCount)
			if math.Abs(got-tc.Expected) > 1e-9 {
				t.Errorf("RankScore(%v, %v, %d, %d) = %.16f, want %.16f",
					tc.Affinity, tc.AgeHours, tc.DistinctFeedCount, tc.FollowedSharerCount, got, tc.Expected)
			}

			publishedAt := now.Add(-time.Duration(tc.AgeHours * float64(time.Hour)))
			gotAt := RankScoreAt(tc.Affinity, publishedAt, tc.DistinctFeedCount, tc.FollowedSharerCount, now)
			if math.Abs(gotAt-tc.Expected) > 1e-9 {
				t.Errorf("RankScoreAt = %.16f, want %.16f", gotAt, tc.Expected)
			}

			gotSocial := ranker.ComputeRankScoreWithSocial(tc.Affinity, tc.AgeHours, tc.DistinctFeedCount, tc.FollowedSharerCount)
			if math.Abs(gotSocial-tc.Expected) > 1e-9 {
				t.Errorf("ComputeRankScoreWithSocial = %.16f, want %.16f", gotSocial, tc.Expected)
			}

			if tc.FollowedSharerCount == 0 {
				gotBase := ranker.ComputeRankScore(tc.Affinity, tc.AgeHours, tc.DistinctFeedCount)
				if math.Abs(gotBase-tc.Expected) > 1e-9 {
					t.Errorf("ComputeRankScore = %.16f, want %.16f", gotBase, tc.Expected)
				}
			}
		})
	}
}
