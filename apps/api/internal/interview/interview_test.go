package interview

import "testing"

func f(v float64) *float64 { return &v }

func TestSynthesizeThresholdsAndOverall(t *testing.T) {
	rows := []answerScore{
		{TechnicalAccuracy: 8, CommunicationClarity: 9, ProblemSolvingApproach: 4, DepthOfKnowledge: 7},
		{TechnicalAccuracy: 9, CommunicationClarity: 8, ProblemSolvingApproach: 4, DepthOfKnowledge: 8},
	}
	s := synthesize(rows, "technical")
	if s.dims.HR != nil {
		t.Fatal("non-HR rounds have no HR dimension")
	}
	// dims: 8.5, 8.5, 4, 7.5 -> mean 7.125 -> 7.13 (JS toFixed rounds the tie up) -> 71.3
	if s.overall != 71.3 {
		t.Fatalf("overall = %v", s.overall)
	}
	if len(s.strengths) != 3 || len(s.weaknesses) != 1 || s.weaknesses[0] != "Problem-solving approach" {
		t.Fatalf("strengths=%v weaknesses=%v", s.strengths, s.weaknesses)
	}
	if s.recommendation != "borderline" {
		t.Fatalf("recommendation %s", s.recommendation)
	}
}

func TestSynthesizeEmptyAndHR(t *testing.T) {
	e := synthesize(nil, "technical")
	if e.recommendation != "no_hire" || e.overall != 0 || len(e.weaknesses) != 1 {
		t.Fatalf("%+v", e)
	}
	hr := synthesize([]answerScore{{TechnicalAccuracy: 9, CommunicationClarity: 9, ProblemSolvingApproach: 9, DepthOfKnowledge: 9, HRReadiness: f(9)}}, "hr")
	if hr.dims.HR == nil || hr.overall != 90 || hr.recommendation != "hire" {
		t.Fatalf("%+v", hr)
	}
	// HR round where the AI never supplied hr_readiness: dimension is skipped, not scored 0.
	noHR := synthesize([]answerScore{{TechnicalAccuracy: 9, CommunicationClarity: 9, ProblemSolvingApproach: 9, DepthOfKnowledge: 9}}, "hr")
	if noHR.dims.HR != nil || noHR.overall != 90 {
		t.Fatalf("%+v", noHR)
	}
}

func TestRecommendationBoundaries(t *testing.T) {
	for v, want := range map[float64]string{80: "hire", 79.99: "borderline", 60: "borderline", 59.99: "no_hire"} {
		if got := recommendationFor(v); got != want {
			t.Errorf("%v => %s want %s", v, got, want)
		}
	}
}
