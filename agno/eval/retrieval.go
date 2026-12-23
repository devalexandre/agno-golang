package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/devalexandre/agno-golang/agno/knowledge"
	"github.com/devalexandre/agno-golang/agno/vectordb"
)

const (
	// TypeRetrieval identifies a retrieval evaluation.
	TypeRetrieval Type = "retrieval"
	// TypeFaithfulness identifies a faithfulness evaluation.
	TypeFaithfulness Type = "faithfulness"
)

// Retriever is all a retrieval evaluation needs: search and return results
// in order. Wrap a knowledge base or vector database with FromKnowledge or
// FromVectorDB, or any other search with RetrieverFunc, to compare vector,
// hybrid or reranked search on the same golden set.
type Retriever interface {
	Retrieve(ctx context.Context, query string, limit int) ([]Hit, error)
}

// Hit is one search result.
type Hit struct {
	// ID is the Document.ID the indexer stored. It is what the golden set's
	// relevant IDs are compared with.
	ID    string  `json:"id"`
	Score float64 `json:"score"`
	// Content is the chunk text, used by FaithfulnessEval.
	Content string `json:"content,omitempty"`
}

// RetrieverFunc adapts a function to Retriever.
type RetrieverFunc func(ctx context.Context, query string, limit int) ([]Hit, error)

// Retrieve calls f.
func (f RetrieverFunc) Retrieve(ctx context.Context, query string, limit int) ([]Hit, error) {
	return f(ctx, query, limit)
}

// FromKnowledge searches a knowledge base with k.Search.
func FromKnowledge(k knowledge.Knowledge) Retriever {
	return RetrieverFunc(func(ctx context.Context, query string, limit int) ([]Hit, error) {
		results, err := k.Search(ctx, query, limit)
		if err != nil {
			return nil, err
		}
		return hitsFromResults(results), nil
	})
}

// FromVectorDB searches a vector database with db.Search, which uses the
// database's configured search type (vector, keyword or hybrid).
func FromVectorDB(db vectordb.VectorDB) Retriever {
	return RetrieverFunc(func(ctx context.Context, query string, limit int) ([]Hit, error) {
		results, err := db.Search(ctx, query, limit, nil)
		if err != nil {
			return nil, err
		}
		return hitsFromResults(results), nil
	})
}

func hitsFromResults(results []*vectordb.SearchResult) []Hit {
	hits := make([]Hit, 0, len(results))
	for _, r := range results {
		if r == nil || r.Document == nil {
			continue
		}
		hits = append(hits, Hit{ID: r.Document.ID, Score: r.Score, Content: r.Document.Content})
	}
	return hits
}

// RetrievalEval scores a search against a golden set with hit@k, recall@k,
// MRR and NDCG@k. It uses no model, so it is fast and deterministic enough
// to run on every pull request.
type RetrievalEval struct {
	Name      string
	Retriever Retriever
	Golden    *GoldenSet
	// K is the cutoff. Default: Golden.K, else DefaultK. The search is asked
	// for exactly K results, so a reranker that cuts results is scored on
	// what it actually returns.
	K int
	// Tags keeps only the cases with any of these tags; empty means all.
	Tags []string
	// MaxErrorRate is the share of cases whose search may still fail after
	// one retry. They are kept in the result with Error set and left out of
	// the metrics. Above it, Run returns an error. 0 stops at the first
	// failure.
	MaxErrorRate float64
	// FilePathToSaveResults, when set, receives the result as JSON.
	FilePathToSaveResults string
	// PrintSummary and PrintResults write a report to Writer (default stdout).
	PrintSummary bool
	PrintResults bool
	Writer       io.Writer

	// Result holds the result of the last Run.
	Result *RetrievalResult
}

// RetrievalCase is the score of one golden case.
type RetrievalCase struct {
	ID    string `json:"id"`
	Query string `json:"query"`
	// Retrieved are the IDs the search returned, in order.
	Retrieved []string `json:"retrieved"`
	// Hits are the full search results, kept for FaithfulnessEval.
	Hits   []Hit   `json:"-"`
	Hit    float64 `json:"hit"`
	Recall float64 `json:"recall"`
	RR     float64 `json:"rr"`
	NDCG   float64 `json:"ndcg"`
	// FirstRank is the position of the first relevant result; 0 means none
	// in the top K.
	FirstRank int     `json:"first_rank"`
	LatencyMs float64 `json:"latency_ms"`
	// Error is set when the search failed even after a retry. The case is
	// left out of the metrics.
	Error string `json:"error,omitempty"`
}

// RetrievalResult is the result of a RetrievalEval.
type RetrievalResult struct {
	K     int             `json:"k"`
	Cases []RetrievalCase `json:"cases"`
	// The means of the per-case scores.
	HitAtK    float64 `json:"hit_at_k"`
	RecallAtK float64 `json:"recall_at_k"`
	MRR       float64 `json:"mrr"`
	NDCGAtK   float64 `json:"ndcg_at_k"`
	// Misses are the IDs of the cases with no relevant result in the top K.
	Misses []string `json:"misses"`
	// Failed are the IDs of the cases whose search failed.
	Failed []string `json:"failed,omitempty"`
	// LatencyStats summarizes the search latency in milliseconds.
	LatencyStats Stats `json:"latency_stats"`
}

// ComputeStats recomputes the means, misses and latency from Cases.
func (r *RetrievalResult) ComputeStats() {
	r.HitAtK, r.RecallAtK, r.MRR, r.NDCGAtK = 0, 0, 0, 0
	r.Misses, r.Failed = nil, nil
	latencies := make([]float64, 0, len(r.Cases))
	scored := 0
	for _, c := range r.Cases {
		if c.Error != "" {
			r.Failed = append(r.Failed, c.ID)
			continue
		}
		scored++
		r.HitAtK += c.Hit
		r.RecallAtK += c.Recall
		r.MRR += c.RR
		r.NDCGAtK += c.NDCG
		if c.Hit == 0 {
			r.Misses = append(r.Misses, c.ID)
		}
		latencies = append(latencies, c.LatencyMs)
	}
	if n := float64(scored); n > 0 {
		r.HitAtK /= n
		r.RecallAtK /= n
		r.MRR /= n
		r.NDCGAtK /= n
	}
	r.LatencyStats = computeStats(latencies)
}

// Metric returns a mean by name: "hit", "recall", "mrr" or "ndcg".
func (r *RetrievalResult) Metric(name string) (float64, bool) {
	switch name {
	case "hit":
		return r.HitAtK, true
	case "recall":
		return r.RecallAtK, true
	case "mrr":
		return r.MRR, true
	case "ndcg":
		return r.NDCGAtK, true
	}
	return 0, false
}

// JSON returns the result as indented JSON.
func (r *RetrievalResult) JSON() ([]byte, error) {
	return json.MarshalIndent(r, "", "  ")
}

// PrintSummary writes the metrics and, under them, the cases that missed
// with what the search returned instead. That list says what to fix. It is
// colored when w is a terminal (see UseColor).
func (r *RetrievalResult) PrintSummary(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	r.printSummary(w, textStyle{color: UseColor(w)})
}

func (r *RetrievalResult) printSummary(w io.Writer, st textStyle) {
	fmt.Fprintf(w, "%s %d cases, k=%d\n", st.bold("Retrieval:"), len(r.Cases), r.K)
	for _, m := range []struct {
		name  string
		value float64
	}{
		{fmt.Sprintf("hit@%d", r.K), r.HitAtK},
		{fmt.Sprintf("recall@%d", r.K), r.RecallAtK},
		{"MRR", r.MRR},
		{fmt.Sprintf("NDCG@%d", r.K), r.NDCGAtK},
	} {
		fmt.Fprintf(w, "  %-10s %.3f  %s\n", m.name, m.value, st.bar(m.value))
	}
	fmt.Fprintf(w, "  %-10s %s\n", "latency", st.dim(fmt.Sprintf("avg %.1f ms · p95 %.1f ms", r.LatencyStats.Avg, r.LatencyStats.P95)))
	if len(r.Failed) > 0 {
		fmt.Fprintf(w, "\n%s left out of the metrics\n", st.red(fmt.Sprintf("Failed (%d):", len(r.Failed))))
		for _, c := range r.Cases {
			if c.Error != "" {
				fmt.Fprintf(w, "  %s: %s\n", st.bold(c.ID), c.Error)
			}
		}
	}
	if len(r.Misses) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s no relevant chunk in the top %d\n", st.yellow(fmt.Sprintf("Missed (%d):", len(r.Misses))), r.K)
	for _, c := range r.Cases {
		if c.Hit != 0 || c.Error != "" {
			continue
		}
		fmt.Fprintf(w, "  %s: %q\n", st.bold(c.ID), c.Query)
		if len(c.Retrieved) == 0 {
			fmt.Fprintln(w, st.dim("    the search returned nothing"))
			continue
		}
		fmt.Fprintf(w, "    %s %s\n", st.dim("returned:"), st.dim(strings.Join(c.Retrieved, ", ")))
	}
}

// PrintResults writes one line per case.
func (r *RetrievalResult) PrintResults(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	for _, c := range r.Cases {
		if c.Error != "" {
			fmt.Fprintf(w, "  %-30s failed: %s\n", c.ID, c.Error)
			continue
		}
		rank := "-"
		if c.FirstRank > 0 {
			rank = fmt.Sprint(c.FirstRank)
		}
		fmt.Fprintf(w, "  %-30s rank %-2s recall %.2f ndcg %.2f  %.0f ms\n", c.ID, rank, c.Recall, c.NDCG, c.LatencyMs)
	}
}

// Run searches every selected case and scores the results.
func (e *RetrievalEval) Run(ctx context.Context) (*RetrievalResult, error) {
	if e.Retriever == nil {
		return nil, errors.New("eval: RetrievalEval needs a Retriever")
	}
	if e.Golden == nil {
		return nil, errors.New("eval: RetrievalEval needs a Golden set")
	}
	cases := e.Golden.Filter(e.Tags...)
	if len(cases) == 0 {
		return nil, fmt.Errorf("eval: no golden case has the tags %v", e.Tags)
	}
	k := e.Golden.k(e.K)
	result := &RetrievalResult{K: k}
	budget := &errorBudget{eval: "retrieval", rate: e.MaxErrorRate, total: len(cases)}
	for _, c := range cases {
		var rc RetrievalCase
		err := retryOnce(ctx, func() (err error) {
			rc, err = scoreCase(ctx, e.Retriever, c, k)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err := budget.fail(err); err != nil {
				return nil, err
			}
			rc = RetrievalCase{ID: c.ID, Query: c.Query, Error: err.Error()}
		}
		result.Cases = append(result.Cases, rc)
	}
	result.ComputeStats()
	e.Result = result

	if err := storeResultInFile(e.FilePathToSaveResults, e.Name, "", TypeRetrieval, result); err != nil {
		return nil, err
	}
	if e.PrintResults {
		result.PrintResults(e.Writer)
	}
	if e.PrintSummary {
		result.PrintSummary(e.Writer)
	}
	return result, nil
}

// scoreCase searches one case and computes its metrics.
func scoreCase(ctx context.Context, r Retriever, c GoldenCase, k int) (RetrievalCase, error) {
	start := time.Now()
	hits, err := r.Retrieve(ctx, c.Query, k)
	latency := time.Since(start)
	if err != nil {
		return RetrievalCase{}, fmt.Errorf("eval: search for case %q failed: %w", c.ID, err)
	}
	ids := make([]string, len(hits))
	for i, h := range hits {
		if h.ID == "" {
			return RetrievalCase{}, fmt.Errorf("eval: case %q: search result %d has no ID; the indexer must store a stable Document.ID for every chunk", c.ID, i+1)
		}
		ids[i] = h.ID
	}
	grades := c.Grades()
	return RetrievalCase{
		ID:        c.ID,
		Query:     c.Query,
		Retrieved: ids,
		Hits:      hits,
		Hit:       HitAtK(ids, grades, k),
		Recall:    RecallAtK(ids, grades, k),
		RR:        ReciprocalRank(ids, grades, k),
		NDCG:      NDCGAtK(ids, grades, k),
		FirstRank: FirstRelevantRank(ids, grades, k),
		LatencyMs: float64(latency.Microseconds()) / 1000,
	}, nil
}
