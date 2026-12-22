package readiness

import (
	"math"

	"github.com/abhyx/abhyx/apps/api/internal/company"
)

// SignificantChange is the score delta (points) that triggers a fresh AI
// insight, per the HLD's AI cost-control strategy.
const SignificantChange = 5.0

// SubScores are the five 0-100 components of a readiness score.
type SubScores struct {
	Aptitude    float64 `json:"aptitude"`
	Coding      float64 `json:"coding"`
	Resume      float64 `json:"resume"`
	Interview   float64 `json:"interview"`
	Consistency float64 `json:"consistency"`
}

// round mimics JS Number(x.toFixed(d)) for non-negative values (ties round up).
func round(x float64, d int) float64 {
	p := math.Pow10(d)
	return math.Floor(x*p+0.5) / p
}

// WeightedScore combines sub-scores using a tier's weights (0-100, 2 d.p.).
func WeightedScore(s SubScores, w company.TierWeights) float64 {
	total := (s.Aptitude*float64(w.AptitudeWeight) +
		s.Coding*float64(w.CodingWeight) +
		s.Resume*float64(w.ResumeWeight) +
		s.Interview*float64(w.InterviewWeight) +
		s.Consistency*float64(w.ConsistencyWeight)) / 100
	return round(total, 2)
}

// ScoreToProbability is a deterministic linear ramp: 0 at <=40 points, 1 at
// >=100.
//
// ASSUMPTION (carried over): neither source document specifies the formula;
// this placeholder is easy to defend and easy to replace with a calibrated
// model, since callers only ever see the resulting `probability`.
func ScoreToProbability(score float64) float64 {
	const floor, ceiling = 40.0, 100.0
	c := math.Max(floor, math.Min(ceiling, score))
	return round((c-floor)/(ceiling-floor), 3)
}
