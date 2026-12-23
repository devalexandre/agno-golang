package eval

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/devalexandre/agno-golang/agno/document"
	"github.com/devalexandre/agno-golang/agno/knowledge/chunking"
	"github.com/devalexandre/agno-golang/agno/models"
)

// A judge that calls a claim supported without citing a chunk must not
// raise the score: that is where small judges hide hallucinations.
func TestFaithfulnessSupportedWithoutChunk(t *testing.T) {
	judge := &fixedJudge{replies: []string{`{"claims": [
		{"text": "run make deploy", "supported": true, "chunk": "deploy.md#1"},
		{"text": "it takes 5 minutes", "supported": true, "chunk": ""},
		{"text": "needs admin", "supported": true, "chunk": "  "}]}`}}
	fc, err := JudgeFaithfulness(context.Background(), judge, oneCaseGolden().Cases[0], []Hit{{ID: "deploy.md#1", Content: "Run make deploy."}}, "x")
	if err != nil {
		t.Fatal(err)
	}
	if !near(fc.Score, 1.0/3) {
		t.Errorf("score = %v, want 1/3", fc.Score)
	}
	if !fc.Claims[1].NoChunk || !fc.Claims[2].NoChunk || fc.Claims[0].NoChunk {
		t.Errorf("claims = %+v", fc.Claims)
	}
	res := &FaithfulnessResult{Cases: []FaithfulnessCase{fc}}
	res.ComputeStats()
	var out bytes.Buffer
	res.PrintSummary(&out)
	if !strings.Contains(out.String(), "cited no chunk") {
		t.Errorf("summary:\n%s", out.String())
	}
}

// flakyRetriever fails the first call for each query in fail, and always
// for the queries in broken.
type flakyRetriever struct {
	calls  map[string]int
	fail   map[string]bool
	broken map[string]bool
}

func (f *flakyRetriever) Retrieve(ctx context.Context, q string, limit int) ([]Hit, error) {
	f.calls[q]++
	if f.broken[q] || (f.fail[q] && f.calls[q] == 1) {
		return nil, errors.New("timeout")
	}
	return []Hit{{ID: "a.md#0", Content: "x"}}, nil
}

func TestRetrievalRetryAndErrorBudget(t *testing.T) {
	g := &GoldenSet{Name: "t", Cases: []GoldenCase{
		{ID: "a", Query: "qa", Relevant: []GoldenRelevant{{ID: "a.md#0"}}},
		{ID: "b", Query: "qb", Relevant: []GoldenRelevant{{ID: "a.md#0"}}},
		{ID: "c", Query: "qc", Relevant: []GoldenRelevant{{ID: "a.md#0"}}},
		{ID: "d", Query: "qd", Relevant: []GoldenRelevant{{ID: "a.md#0"}}},
	}}
	r := &flakyRetriever{calls: map[string]int{}, fail: map[string]bool{"qa": true}, broken: map[string]bool{"qb": true}}

	// 0 allows no failure that survives the retry.
	if _, err := (&RetrievalEval{Retriever: r, Golden: g}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "1 of 4 cases failed") {
		t.Fatalf("strict run = %v", err)
	}

	r.calls = map[string]int{}
	res, err := (&RetrievalEval{Retriever: r, Golden: g, MaxErrorRate: 0.25}).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if r.calls["qa"] != 2 {
		t.Errorf("qa searched %d times, want a retry", r.calls["qa"])
	}
	if len(res.Failed) != 1 || res.Failed[0] != "b" || res.Cases[1].Error == "" {
		t.Errorf("failed = %v, cases = %+v", res.Failed, res.Cases)
	}
	if res.HitAtK != 1 {
		t.Errorf("hit@k = %v: the failed case must be left out, not count as a miss", res.HitAtK)
	}
	var out bytes.Buffer
	res.PrintSummary(&out)
	if !strings.Contains(out.String(), "Failed (1)") || strings.Contains(out.String(), "Missed") {
		t.Errorf("summary:\n%s", out.String())
	}

	// Two failures out of four is above 25%.
	r.calls, r.broken["qc"] = map[string]int{}, true
	if _, err := (&RetrievalEval{Retriever: r, Golden: g, MaxErrorRate: 0.25}).Run(context.Background()); err == nil {
		t.Error("two failures under a 25% budget")
	}
}

// brokenOnceJudge returns broken JSON for the case whose answer is bad, and
// good JSON otherwise.
type brokenForJudge struct{ bad string }

func (j brokenForJudge) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	if strings.Contains(msgs[1].Content, j.bad) {
		return &models.MessageResponse{Content: `{"claims": [`}, nil
	}
	return &models.MessageResponse{Content: `{"claims": []}`}, nil
}

func TestFaithfulnessCaseErrorDoesNotStopTheRun(t *testing.T) {
	g := &GoldenSet{Name: "t", Cases: []GoldenCase{
		{ID: "a", Query: "good question", Relevant: []GoldenRelevant{{ID: "x"}}},
		{ID: "b", Query: "bad question", Relevant: []GoldenRelevant{{ID: "x"}}},
		{ID: "c", Query: "another good one", Relevant: []GoldenRelevant{{ID: "x"}}},
	}}
	e := &FaithfulnessEval{Retriever: staticHits(), Generate: echoQuery, Judge: brokenForJudge{bad: "bad question"}, Golden: g, MaxErrorRate: 0.34}
	res, err := e.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Failed) != 1 || res.Failed[0] != "b" || !strings.Contains(res.Cases[1].Error, "JSON") {
		t.Errorf("result = %+v", res)
	}
	if res.Score != 1 {
		t.Errorf("score = %v, want 1 over the two cases that worked", res.Score)
	}
	e.MaxErrorRate = 0
	if _, err := e.Run(context.Background()); err == nil {
		t.Error("strict run passed with a broken judge")
	}
}

func staticHits() Retriever {
	return RetrieverFunc(func(ctx context.Context, q string, limit int) ([]Hit, error) {
		return []Hit{{ID: "x", Content: "text"}}, nil
	})
}

func echoQuery(ctx context.Context, q string, hits []Hit) (string, error) {
	return "answer to " + q, nil
}

// A paragraph repeated in another file must not make a changed chunk look
// moved there.
func TestCheckMovedOnlyWithinTheFile(t *testing.T) {
	root := t.TempDir()
	writeDocs(t, root, map[string]string{
		"a.md": "Contact support.\n\nDeploy with make deploy.",
		"b.md": "Billing.\n\nContact support.",
	})
	g := goldenCiting(t, "a.md#0")
	src := FromDir(root, paragraphs)
	lock, err := LockGolden(context.Background(), g, src)
	if err != nil {
		t.Fatal(err)
	}
	writeDocs(t, root, map[string]string{"a.md": "Open a ticket.\n\nDeploy with make deploy."})
	report, err := CheckGolden(context.Background(), g, lock, src)
	if err != nil {
		t.Fatal(err)
	}
	e := report.Entries[0]
	if e.State != ChunkChanged || e.SuggestedID != "" || len(e.AlsoAt) != 1 || e.AlsoAt[0] != "b.md#1" {
		t.Fatalf("entry = %+v, want changed with the other file as a hint", e)
	}
	var out bytes.Buffer
	report.Print(&out)
	if !strings.Contains(out.String(), "also in b.md#1 (another file, so not a move)") {
		t.Errorf("report:\n%s", out.String())
	}

	// Inserting a paragraph above it in the same file is still a move.
	writeDocs(t, root, map[string]string{"a.md": "New intro.\n\nContact support.\n\nDeploy with make deploy."})
	report, _ = CheckGolden(context.Background(), g, lock, src)
	if e := report.Entries[0]; e.State != ChunkMoved || e.SuggestedID != "a.md#1" || len(e.AlsoAt) != 0 {
		t.Errorf("entry = %+v, want moved to a.md#1", e)
	}
}

func TestChunkFileFormats(t *testing.T) {
	for id, want := range map[string]string{
		"docs/a.md#3":       "docs/a.md",
		"docs/a.md_chunk_3": "docs/a.md",
		"docs/a.md_12":      "docs/a.md",
		"docs/a.md":         "docs/a.md",
		"v2_notes.md_1":     "v2_notes.md",
	} {
		if got := chunkFile(id); got != want {
			t.Errorf("chunkFile(%q) = %q, want %q", id, got, want)
		}
	}
}

func TestFromDirStrategy(t *testing.T) {
	root := t.TempDir()
	writeDocs(t, root, map[string]string{"guide/deploy.md": "# Deploy\n\nRun make deploy.\n\n## Rollback\n\nRun make rollback."})

	// PageChunker names chunks "<path>_<n>" from 1: the source keeps those
	// names, so they match the index.
	src, err := FromDirStrategy(root, chunking.NewPageMarkdownChunking(1000, 2))
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := src.Chunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := chunks["guide/deploy.md_1"]; !ok || len(chunks) == 0 {
		t.Errorf("chunks = %v, want PageChunker IDs", keysOf(chunks))
	}

	// The base strategies use "<path>_chunk_<n>".
	src, _ = FromDirStrategy(root, chunking.NewMarkdownChunking(1000, 0))
	chunks, _ = src.Chunks(context.Background())
	if _, ok := chunks["guide/deploy.md_chunk_0"]; !ok {
		t.Errorf("chunks = %v, want markdown chunker IDs", keysOf(chunks))
	}

	// A strategy error comes out, instead of every chunk going missing.
	src, _ = FromDirStrategy(root, failingStrategy{})
	if _, err := src.Chunks(context.Background()); err == nil || !strings.Contains(err.Error(), "guide/deploy.md") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("strategy error = %v", err)
	}

	// Chunkers that split differently each time are refused.
	for _, s := range []document.ChunkingStrategy{chunking.NewSemanticChunking(nil, 100, 0.5), chunking.NewAgenticChunking(nil, 100, 0)} {
		if _, err := FromDirStrategy(root, s); err == nil || !strings.Contains(err.Error(), "deterministic") {
			t.Errorf("%T accepted: %v", s, err)
		}
	}
}

type failingStrategy struct{}

func (failingStrategy) Chunk(*document.Document) ([]*document.Document, error) {
	return nil, errors.New("boom")
}
func (failingStrategy) GetChunkSize() int { return 0 }
func (failingStrategy) GetOverlap() int   { return 0 }

func keysOf(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestKeywordFoldsAccents(t *testing.T) {
	r := KeywordRetriever(map[string]string{
		"pt": "A configuracao do servico fica em config.yaml.",
		"en": "Deploy with make deploy.",
	})
	hits, _ := r.Retrieve(context.Background(), "Onde fica a configuração do serviço?", 1)
	if len(hits) != 1 || hits[0].ID != "pt" {
		t.Errorf("hits = %+v", hits)
	}
}

func TestTruncateKeepsRunes(t *testing.T) {
	got := truncate("ação", 2)
	if got != "aç…" {
		t.Errorf("truncate = %q", got)
	}
	if !strings.HasPrefix(truncate(strings.Repeat("é", 300), 200), "é") {
		t.Error("cut a letter")
	}
}

type nilModel struct{}

func (nilModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	return nil, nil
}

func TestModelGeneratorNilResponse(t *testing.T) {
	if _, err := ModelGenerator(nilModel{}, "")(context.Background(), "q", nil); err == nil {
		t.Error("nil response accepted")
	}
}

// countingJudge counts calls, to check the suite retries a failed judgment.
type countingJudge struct {
	calls atomic.Int32
	bad   string
}

func (j *countingJudge) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	j.calls.Add(1)
	if strings.Contains(msgs[len(msgs)-1].Content, j.bad) {
		return &models.MessageResponse{Content: "not json"}, nil
	}
	if strings.Contains(msgs[0].Content, "atomic factual claims") {
		return &models.MessageResponse{Content: `{"claims": []}`}, nil
	}
	return &models.MessageResponse{Content: `{"accuracy_score": 9, "accuracy_reason": "ok"}`}, nil
}
