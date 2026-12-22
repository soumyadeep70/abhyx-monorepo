package coding

import (
	"testing"

	"github.com/abhyx/abhyx/apps/api/internal/integrations/judge0"
)

func TestOverallNeverAcceptsFailingRuns(t *testing.T) {
	cases := []struct {
		passed, total int
		worst         judge0.Status
		want          judge0.Status
	}{
		{3, 3, judge0.Accepted, judge0.Accepted},
		{2, 3, judge0.WrongAnswer, judge0.WrongAnswer},
		{0, 3, judge0.CompileError, judge0.CompileError},
		// Regression: the original returned "accepted" here (unknown Judge0 status → "pending",
		// whose severity never beat "accepted") while passing only 2 of 3 cases.
		{2, 3, judge0.Accepted, judge0.RuntimeError},
		{2, 3, judge0.Pending, judge0.RuntimeError},
	}
	for _, c := range cases {
		if got := overall(c.passed, c.total, c.worst); got != c.want {
			t.Errorf("overall(%d,%d,%s)=%s want %s", c.passed, c.total, c.worst, got, c.want)
		}
	}
}

func TestJudge0StatusMapping(t *testing.T) {
	want := map[int]judge0.Status{3: judge0.Accepted, 4: judge0.WrongAnswer, 5: judge0.TLE, 6: judge0.CompileError, 7: judge0.RuntimeError, 11: judge0.RuntimeError, 13: judge0.RuntimeError, 14: judge0.RuntimeError, 1: judge0.Pending, 2: judge0.Pending}
	for id, w := range want {
		if got := judge0.MapStatus(id); got != w {
			t.Errorf("status %d => %s want %s", id, got, w)
		}
	}
	if judge0.IsTerminal(2) || !judge0.IsTerminal(3) || !judge0.IsTerminal(14) {
		t.Error("terminal range wrong")
	}
}
