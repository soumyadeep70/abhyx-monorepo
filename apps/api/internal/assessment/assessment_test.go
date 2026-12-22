package assessment

import (
	"encoding/json"
	"testing"
)

func TestAnswersEqualIgnoresKeyOrderAndWhitespace(t *testing.T) {
	a := json.RawMessage(`{"b": 2, "a": [1,2]}`)
	b := json.RawMessage(`{"a":[1,2],"b":2}`)
	if !answersEqual(a, b) {
		t.Fatal("structurally equal documents must match (the original compared JSON.stringify output)")
	}
	if answersEqual(json.RawMessage(`{"a":[1,2]}`), json.RawMessage(`{"a":[2,1]}`)) {
		t.Fatal("array order is significant")
	}
	if answersEqual(json.RawMessage(`{"choice":"A"}`), json.RawMessage(`{"choice":"a"}`)) {
		t.Fatal("comparison is case-sensitive")
	}
	if answersEqual(json.RawMessage(`not json`), json.RawMessage(`{}`)) {
		t.Fatal("garbage never matches")
	}
}

func TestHeuristicErrorType(t *testing.T) {
	two, ten := 2, 10
	cases := []struct {
		t    *int
		h    int
		want string
	}{{nil, 1, "conceptual"}, {&two, 0, "careless"}, {&ten, 0, "unknown"}, {nil, 0, "unknown"}, {&two, 2, "conceptual"}}
	for _, c := range cases {
		if got := heuristicErrorType(c.t, c.h); got != c.want {
			t.Errorf("heuristicErrorType(%v,%d)=%s want %s", c.t, c.h, got, c.want)
		}
	}
}

func TestLabel(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	cases := []struct {
		n    int64
		acc  *float64
		want string
	}{{4, f(1), "insufficient_data"}, {5, f(0.75), "strong"}, {5, f(0.74), "improving"}, {5, f(0.5), "improving"}, {5, f(0.49), "weak"}, {9, nil, "weak"}}
	for _, c := range cases {
		if got := label(c.n, c.acc); got != c.want {
			t.Errorf("label(%d,%v)=%s want %s", c.n, c.acc, got, c.want)
		}
	}
}
