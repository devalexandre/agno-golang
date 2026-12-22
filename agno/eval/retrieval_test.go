package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/document"
	"github.com/devalexandre/agno-golang/agno/knowledge"
	"github.com/devalexandre/agno-golang/agno/vectordb"
)

// staticRetriever answers each query with fixed IDs and records the limit.
type staticRetriever struct {
	answers map[string][]string
	limits  []int
}

func (s *staticRetriever) Retrieve(ctx context.Context, query string, limit int) ([]Hit, error) {
	s.limits = append(s.limits, limit)
	var hits []Hit
	for i, id := range s.answers[query] {
		hits = append(hits, Hit{ID: id, Score: 1 - float64(i)/10, Content: "text of " + id})
	}
	return hits, nil
}

func goldenFor(t *testing.T) *GoldenSet {
	t.Helper()
	g, err := ParseGoldenSet([]byte(`name: t
k: 3
cases:
  - id: first
    query: q1
    relevant: [{id: a}]
    tags: [smoke]
  - id: second
    query: q2
    relevant: [{id: a}, {id: b}]
  - id: third
    query: q3
    relevant: [{id: a}, {id: z}]
    tags: [smoke]
  - id: miss
    query: q4
    relevant: [{id: a}]
`))
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestRetrievalEval(t *testing.T) {
	r := &staticRetriever{answers: map[string][]string{
		"q1": {"a", "b", "c"},
		"q2": {"x", "a", "b"},
		"q3": {"x", "y", "a"},
		"q4": {"x", "y", "z"},
	}}
	var out bytes.Buffer
	path := filepath.Join(t.TempDir(), "res", "retrieval.json")
	e := &RetrievalEval{Name: "docs", Retriever: r, Golden: goldenFor(t), PrintSummary: true, PrintResults: true, Writer: &out, FilePathToSaveResults: path}
	res, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.K != 3 || len(res.Cases) != 4 {
		t.Fatalf("K=%d cases=%d", res.K, len(res.Cases))
	}
	for _, l := range r.limits {
		if l != 3 {
			t.Fatalf("searched with limit %d, want k=3", l)
		}
	}
	// Means of the hand-computed table: hit (1+1+1+0)/4, recall (1+1+0.5+0)/4, RR (1+0.5+1/3+0)/4.
	if !near(res.HitAtK, 0.75) || !near(res.RecallAtK, 0.625) || !near(res.MRR, (1+0.5+1.0/3)/4) {
		t.Errorf("means hit=%v recall=%v mrr=%v", res.HitAtK, res.RecallAtK, res.MRR)
	}
	if len(res.Misses) != 1 || res.Misses[0] != "miss" {
		t.Errorf("Misses = %v", res.Misses)
	}
	if v, ok := res.Metric("mrr"); !ok || v != res.MRR {
		t.Error("Metric(mrr)")
	}
	if _, ok := res.Metric("nope"); ok {
		t.Error("Metric accepted an unknown name")
	}
	report := out.String()
	for _, want := range []string{"hit@3", "MRR", "Missed (1)", `miss: "q4"`, "returned: x, y, z"} {
		if !strings.Contains(report, want) {
			t.Errorf("report misses %q:\n%s", want, report)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var stored struct {
		Type   Type            `json:"eval_type"`
		Result RetrievalResult `json:"result"`
	}
	if err := json.Unmarshal(data, &stored); err != nil || stored.Type != TypeRetrieval || len(stored.Result.Cases) != 4 {
		t.Errorf("stored result: %v %+v", err, stored)
	}
}

func TestRetrievalEvalTagsAndK(t *testing.T) {
	r := &staticRetriever{answers: map[string][]string{"q1": {"x", "a"}, "q3": {"a"}}}
	res, err := (&RetrievalEval{Retriever: r, Golden: goldenFor(t), K: 1, Tags: []string{"smoke"}}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Cases) != 2 || res.K != 1 {
		t.Fatalf("cases=%d K=%d", len(res.Cases), res.K)
	}
	if res.Cases[0].Hit != 0 || res.Cases[1].Hit != 1 {
		t.Errorf("with k=1, case first should miss and third hit: %+v", res.Cases)
	}
	if _, err := (&RetrievalEval{Retriever: r, Golden: goldenFor(t), Tags: []string{"none"}}).Run(context.Background()); err == nil {
		t.Error("no matching tags accepted")
	}
}

func TestRetrievalEvalErrors(t *testing.T) {
	g := goldenFor(t)
	if _, err := (&RetrievalEval{Golden: g}).Run(context.Background()); err == nil {
		t.Error("missing retriever accepted")
	}
	if _, err := (&RetrievalEval{Retriever: &staticRetriever{}}).Run(context.Background()); err == nil {
		t.Error("missing golden set accepted")
	}
	failing := RetrieverFunc(func(context.Context, string, int) ([]Hit, error) { return nil, errors.New("qdrant is down") })
	if _, err := (&RetrievalEval{Retriever: failing, Golden: g}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "qdrant is down") {
		t.Errorf("search error = %v", err)
	}
	noID := RetrieverFunc(func(context.Context, string, int) ([]Hit, error) { return []Hit{{Content: "x"}}, nil })
	if _, err := (&RetrievalEval{Retriever: noID, Golden: g}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "stable Document.ID") {
		t.Errorf("result without ID = %v", err)
	}
}

// fakeKnowledge implements only Search.
type fakeKnowledge struct{ knowledge.Knowledge }

func (fakeKnowledge) Search(ctx context.Context, query string, n int) ([]*knowledge.SearchResult, error) {
	return []*knowledge.SearchResult{
		{Document: &document.Document{ID: "a", Content: "A"}, Score: 0.9},
		nil,
		{Document: &document.Document{ID: "b", Content: "B"}, Score: 0.5},
	}[:min(n+1, 3)], nil
}

// fakeVectorDB implements only Search.
type fakeVectorDB struct {
	vectordb.VectorDB
	limit int
}

func (f *fakeVectorDB) Search(ctx context.Context, query string, limit int, filters map[string]interface{}) ([]*vectordb.SearchResult, error) {
	f.limit = limit
	return []*vectordb.SearchResult{{Document: &document.Document{ID: "c", Content: "C"}, Score: 0.7}}, nil
}

func TestAdapters(t *testing.T) {
	hits, err := FromKnowledge(fakeKnowledge{}).Retrieve(context.Background(), "q", 2)
	if err != nil || len(hits) != 2 || hits[0].ID != "a" || hits[1].ID != "b" || hits[1].Content != "B" {
		t.Errorf("FromKnowledge = %+v, %v (nil results skipped)", hits, err)
	}
	db := &fakeVectorDB{}
	hits, err = FromVectorDB(db).Retrieve(context.Background(), "q", 4)
	if err != nil || len(hits) != 1 || hits[0].ID != "c" || hits[0].Score != 0.7 || db.limit != 4 {
		t.Errorf("FromVectorDB = %+v, %v, limit %d", hits, err, db.limit)
	}
}
