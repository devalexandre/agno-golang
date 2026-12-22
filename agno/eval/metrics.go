package eval

import "math"

// The retrieval metrics compare the IDs a search returned, in order, with
// the relevant IDs of a golden case. relevant maps each relevant ID to its
// grade (see GoldenRelevant.Grade); an ID missing from the map has grade 0.
// Only the first k retrieved IDs count. Duplicated IDs count once, at their
// first position.

// topK returns the first k distinct IDs of retrieved.
func topK(retrieved []string, k int) []string {
	if k <= 0 {
		return nil
	}
	seen := make(map[string]bool, k)
	out := make([]string, 0, k)
	for _, id := range retrieved {
		if len(out) == k {
			break
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// numRelevant counts the IDs with a grade above zero.
func numRelevant(relevant map[string]float64) int {
	n := 0
	for _, g := range relevant {
		if g > 0 {
			n++
		}
	}
	return n
}

// HitAtK is 1 when at least one relevant ID is in the first k results, else 0.
func HitAtK(retrieved []string, relevant map[string]float64, k int) float64 {
	if FirstRelevantRank(retrieved, relevant, k) > 0 {
		return 1
	}
	return 0
}

// RecallAtK is the share of relevant IDs found in the first k results. With
// no relevant IDs it is 0.
func RecallAtK(retrieved []string, relevant map[string]float64, k int) float64 {
	total := numRelevant(relevant)
	if total == 0 {
		return 0
	}
	found := 0
	for _, id := range topK(retrieved, k) {
		if relevant[id] > 0 {
			found++
		}
	}
	return float64(found) / float64(total)
}

// FirstRelevantRank is the 1-based position of the first relevant ID in the
// first k results, or 0 when there is none.
func FirstRelevantRank(retrieved []string, relevant map[string]float64, k int) int {
	for i, id := range topK(retrieved, k) {
		if relevant[id] > 0 {
			return i + 1
		}
	}
	return 0
}

// ReciprocalRank is 1 divided by the position of the first relevant ID in
// the first k results, or 0 when there is none. Its mean over the queries is
// the MRR.
func ReciprocalRank(retrieved []string, relevant map[string]float64, k int) float64 {
	if r := FirstRelevantRank(retrieved, relevant, k); r > 0 {
		return 1 / float64(r)
	}
	return 0
}

// NDCGAtK rewards relevant IDs, weighted by grade, in the first positions:
// DCG@k = sum over i of (2^grade(i) - 1) / log2(i + 1), divided by the DCG of
// the ideal order (relevant IDs sorted by grade). With no relevant IDs it is 0.
func NDCGAtK(retrieved []string, relevant map[string]float64, k int) float64 {
	top := topK(retrieved, k)
	dcg := 0.0
	for i, id := range top {
		dcg += gain(relevant[id]) / math.Log2(float64(i+2))
	}

	grades := make([]float64, 0, len(relevant))
	for _, g := range relevant {
		if g > 0 {
			grades = append(grades, g)
		}
	}
	// Highest grades first.
	for i := 1; i < len(grades); i++ {
		for j := i; j > 0 && grades[j] > grades[j-1]; j-- {
			grades[j], grades[j-1] = grades[j-1], grades[j]
		}
	}
	idcg := 0.0
	for i := 0; i < len(grades) && i < k; i++ {
		idcg += gain(grades[i]) / math.Log2(float64(i+2))
	}
	if idcg == 0 {
		return 0
	}
	return dcg / idcg
}

func gain(grade float64) float64 {
	if grade <= 0 {
		return 0
	}
	return math.Pow(2, grade) - 1
}
