package eval

import (
	"math"
	"testing"
)

func grades(ids ...string) map[string]float64 {
	m := map[string]float64{}
	for _, id := range ids {
		m[id] = 1
	}
	return m
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

// TestRetrievalMetricsByHand uses the cases of the specification, computed by hand.
func TestRetrievalMetricsByHand(t *testing.T) {
	cases := []struct {
		retrieved, relevant []string
		hit, recall, rr     float64
	}{
		{[]string{"a", "b", "c"}, []string{"a"}, 1, 1, 1},
		{[]string{"x", "a", "b"}, []string{"a", "b"}, 1, 1, 0.5},
		{[]string{"x", "y", "a"}, []string{"a", "z"}, 1, 0.5, 0.333},
		{[]string{"x", "y", "z"}, []string{"a"}, 0, 0, 0},
	}
	for _, c := range cases {
		rel := grades(c.relevant...)
		if got := HitAtK(c.retrieved, rel, 3); got != c.hit {
			t.Errorf("HitAtK(%v, %v) = %v, want %v", c.retrieved, c.relevant, got, c.hit)
		}
		if got := RecallAtK(c.retrieved, rel, 3); !near(got, c.recall) {
			t.Errorf("RecallAtK(%v, %v) = %v, want %v", c.retrieved, c.relevant, got, c.recall)
		}
		if got := ReciprocalRank(c.retrieved, rel, 3); !near(got, c.rr) {
			t.Errorf("ReciprocalRank(%v, %v) = %v, want %v", c.retrieved, c.relevant, got, c.rr)
		}
	}
}

func TestMetricsOnlyCountTopK(t *testing.T) {
	rel := grades("a")
	got := []string{"x", "y", "a"}
	if HitAtK(got, rel, 2) != 0 || RecallAtK(got, rel, 2) != 0 || ReciprocalRank(got, rel, 2) != 0 || NDCGAtK(got, rel, 2) != 0 {
		t.Error("a relevant ID past k counted")
	}
	if FirstRelevantRank(got, rel, 3) != 3 {
		t.Error("FirstRelevantRank != 3")
	}
	// A duplicated ID takes one position only.
	if r := FirstRelevantRank([]string{"x", "x", "a"}, rel, 2); r != 2 {
		t.Errorf("FirstRelevantRank with a duplicate = %d, want 2", r)
	}
	if HitAtK(nil, rel, 3) != 0 || RecallAtK(got, nil, 3) != 0 || NDCGAtK(got, nil, 3) != 0 {
		t.Error("empty inputs should score 0")
	}
}

func TestNDCGGrades(t *testing.T) {
	rel := map[string]float64{"a": 2, "b": 1}
	if got := NDCGAtK([]string{"a", "b", "x"}, rel, 3); !near(got, 1) {
		t.Errorf("ideal order NDCG = %v, want 1", got)
	}
	inverted := NDCGAtK([]string{"b", "a", "x"}, rel, 3)
	if inverted >= 1 || inverted <= 0 {
		t.Errorf("inverted order NDCG = %v, want between 0 and 1", inverted)
	}
	// By hand: DCG = 1/log2(2) + 3/log2(3) = 2.8928; IDCG = 3 + 1/log2(3) = 3.6309.
	if !near(inverted, 2.8928/3.6309) {
		t.Errorf("inverted order NDCG = %v, want %v", inverted, 2.8928/3.6309)
	}
	if got := NDCGAtK([]string{"x", "a"}, rel, 3); got >= NDCGAtK([]string{"a", "x"}, rel, 3) {
		t.Error("a relevant ID lower in the list should score less")
	}
	// Zero-grade entries do not count as relevant.
	if got := RecallAtK([]string{"a"}, map[string]float64{"a": 1, "b": 0}, 3); got != 1 {
		t.Errorf("RecallAtK with a grade-0 entry = %v, want 1", got)
	}
}
