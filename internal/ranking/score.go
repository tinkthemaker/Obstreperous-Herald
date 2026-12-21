package ranking

import (
	"math"
	"time"
)

// RankScore implements the unified attention-firewall sort score shared by
// the reading stream, Front Page edition generator, ranker, and offline PWA.
// Affinity is clamped to [-1, 1], ageHours to >= 0, distinctFeedCount to >= 1,
// and followedSharerCount to >= 0.
func RankScore(affinity float64, ageHours float64, distinctFeedCount int, followedSharerCount int) float64 {
	clamped := rankClamp(affinity)
	if ageHours < 0 {
		ageHours = 0
	}
	feeds := distinctFeedCount
	if feeds < 1 {
		feeds = 1
	}
	sharers := followedSharerCount
	if sharers < 0 {
		sharers = 0
	}
	return 2.0*clamped +
		math.Exp(-ageHours/rankAgeHalfLifeHours) +
		rankFeedCorroborationCoef*math.Log(float64(feeds)) +
		rankSocialCorroborationCoef*math.Log1p(float64(sharers))
}

// RankScoreAt computes RankScore using the age between publishedAt and now.
func RankScoreAt(affinity float64, publishedAt time.Time, distinctFeedCount int, followedSharerCount int, now time.Time) float64 {
	return RankScore(affinity, now.Sub(publishedAt).Hours(), distinctFeedCount, followedSharerCount)
}
