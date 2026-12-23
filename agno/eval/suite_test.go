package eval

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
)

// suiteFixture writes docs, a golden set, its lock and a suite file in a
// temp dir and returns the paths.
type suiteFixture struct {
	dir, golden, suite, baseline, docs string
}

func newSuiteFixture(t *testing.T, suiteYAML string) suiteFixture {
	t.Helper()
	dir := t.TempDir()
	f := suiteFixture{dir: dir, golden: filepath.Join(dir, "golden.yaml"), suite: filepath.Join(dir, "suite.yaml"),
		baseline: filepath.Join(dir, "baseline.json"), docs: filepath.Join(dir, "docs")}
	writeDocs(t, f.docs, map[string]string{
		"deploy.md": "Intro.\n\nRun make deploy to publish to Cloud Run.",
		"rules.md":  "Discounts are capped at 10% per order.",
	})
	os.WriteFile(f.golden, []byte(`name: t
k: 2
cases:
  - id: deploy
    query: how do I deploy?
    relevant: [{id: "deploy.md#1"}]
    expected_answer: make deploy
    tags: [smoke]
  - id: discount
    query: what is the discount cap?
    relevant: [{id: "rules.md#0"}]
    tags: [smoke]
  - id: extra
    query: something else
    relevant: [{id: "deploy.md#0"}]
`), 0o644)
	suiteYAML = strings.ReplaceAll(suiteYAML, "GOLDEN", f.golden)
	suiteYAML = strings.ReplaceAll(suiteYAML, "BASELINE", f.baseline)
	os.WriteFile(f.suite, []byte(suiteYAML), 0o644)
	g, err := LoadGoldenSet(f.golden)
	if err != nil {
		t.Fatal(err)
	}
	lock, err := LockGolden(context.Background(), g, FromDir(f.docs, paragraphs))
	if err != nil {
		t.Fatal(err)
	}
	WriteLock(LockPath(f.golden), lock)
	return f
}

const prSuite = `golden: GOLDEN
baseline: BASELINE
profiles:
  pr:
    tags: [smoke]
    check_golden: true
    retrieval:
      k: 2
      min:      { hit: 0.5, mrr: 0.5 }
      max_drop: { hit: 0.02, mrr: 0.03 }
`

// mapRetriever answers each query with fixed IDs.
func mapRetriever(answers map[string][]string) Retriever {
	return RetrieverFunc(func(ctx context.Context, q string, limit int) ([]Hit, error) {
		var hits []Hit
		for _, id := range answers[q] {
			hits = append(hits, Hit{ID: id, Content: "content of " + id})
		}
		if len(hits) > limit {
			hits = hits[:limit]
		}
		return hits, nil
	})
}

var goodSearch = map[string][]string{
	"how do I deploy?":          {"deploy.md#1", "rules.md#0"},
	"what is the discount cap?": {"rules.md#0"},
	"something else":            {"deploy.md#0"},
}

func runSuite(t *testing.T, f suiteFixture, profile string, r Retriever, extra func(*Suite)) *SuiteResult {
	t.Helper()
	cfg, err := LoadSuiteConfig(f.suite)
	if err != nil {
		t.Fatal(err)
	}
	s := &Suite{Config: cfg, Profile: profile, Retriever: r, Chunks: FromDir(f.docs, paragraphs)}
	if extra != nil {
		extra(s)
	}
	res, err := s.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestSuitePassesAndBaseline(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	res := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	if res.ExitCode != ExitPassed || !res.Passed {
		var out bytes.Buffer
		res.Print(&out)
		t.Fatalf("exit %d:\n%s", res.ExitCode, out.String())
	}
	if len(res.Retrieval.Cases) != 2 {
		t.Errorf("pr profile ran %d cases, want the 2 smoke cases", len(res.Retrieval.Cases))
	}
	for _, g := range res.Gates {
		if g.Kind == "max_drop" && g.Note != "no baseline yet" {
			t.Errorf("gate without a baseline: %+v", g)
		}
	}

	out := filepath.Join(f.dir, "out.json")
	if err := res.WriteJSON(out); err != nil {
		t.Fatal(err)
	}
	if err := PromoteBaseline(out, f.baseline); err != nil {
		t.Fatal(err)
	}

	// Same search again: compared with the baseline and still passing.
	again := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	if again.ExitCode != ExitPassed || again.Baseline == nil || again.Baseline.Shared != 2 {
		t.Fatalf("second run: exit %d baseline %+v", again.ExitCode, again.Baseline)
	}
}

// TestSuiteDropFails: still above min, but below the baseline by more than
// max_drop.
func TestSuiteDropFails(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	res := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	res.WriteJSON(f.baseline)

	worse := map[string][]string{
		"how do I deploy?":          {"rules.md#0", "deploy.md#1"}, // relevant moved to rank 2: MRR drops
		"what is the discount cap?": {"rules.md#0"},
	}
	res = runSuite(t, f, "pr", mapRetriever(worse), nil)
	if res.ExitCode != ExitFailed {
		t.Fatalf("exit %d, want %d", res.ExitCode, ExitFailed)
	}
	var mrrGate GateResult
	for _, g := range res.Gates {
		if g.Metric == "mrr" && g.Kind == "max_drop" {
			mrrGate = g
		}
		if g.Metric == "mrr" && g.Kind == "min" && !g.Passed {
			t.Error("MRR 0.75 is above min 0.5 and should pass the min gate")
		}
	}
	if mrrGate.Passed || !near(mrrGate.Baseline, 1) || !near(mrrGate.Value, 0.75) {
		t.Errorf("mrr drop gate = %+v", mrrGate)
	}
	var out bytes.Buffer
	res.Print(&out)
	if !strings.Contains(out.String(), "FAIL retrieval    mrr") || !strings.Contains(out.String(), "Profile pr: FAILED") {
		t.Errorf("report:\n%s", out.String())
	}
	if md := res.Markdown(); !strings.Contains(md, "| retrieval | mrr | 0.750 | max drop 0.030 | 1.000 | ❌ |") {
		t.Errorf("markdown:\n%s", md)
	}
	if err := PromoteBaseline(filepath.Join(f.dir, "failed.json"), f.baseline); err == nil {
		t.Error("promoted a missing file")
	}
	failed := filepath.Join(f.dir, "failed.json")
	res.WriteJSON(failed)
	if err := PromoteBaseline(failed, f.baseline); err == nil || !strings.Contains(err.Error(), "did not pass") {
		t.Errorf("promoting a failed run = %v", err)
	}
}

func TestSuiteMinFails(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	res := runSuite(t, f, "pr", mapRetriever(map[string][]string{}), nil)
	if res.ExitCode != ExitFailed {
		t.Errorf("exit %d, want %d", res.ExitCode, ExitFailed)
	}
}

// TestSuiteNeedsReview: a changed chunk gives exit 3 even with perfect metrics.
func TestSuiteNeedsReview(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	writeDocs(t, f.docs, map[string]string{"rules.md": "Discounts are capped at 15% per order."})
	res := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	if res.ExitCode != ExitNeedsReview || res.Passed {
		t.Fatalf("exit %d, want %d", res.ExitCode, ExitNeedsReview)
	}
	for _, g := range res.Gates {
		if !g.Passed {
			t.Errorf("metrics should be fine: %+v", g)
		}
	}
	var out bytes.Buffer
	res.Print(&out)
	if !strings.Contains(out.String(), "NEEDS REVIEW") || !strings.Contains(out.String(), "changed   rules.md#0") {
		t.Errorf("report:\n%s", out.String())
	}
	if !strings.Contains(res.Markdown(), "| `rules.md#0` | changed | discount |") {
		t.Errorf("markdown:\n%s", res.Markdown())
	}
}

func TestSuiteBaselineSharedCasesOnly(t *testing.T) {
	f := newSuiteFixture(t, `golden: GOLDEN
baseline: BASELINE
profiles:
  all:
    retrieval:
      max_drop: { hit: 0 }
  pr:
    tags: [smoke]
    retrieval:
      max_drop: { hit: 0 }
`)
	// Baseline from a run over every case, where "extra" missed.
	search := map[string][]string{"how do I deploy?": {"deploy.md#1"}, "what is the discount cap?": {"rules.md#0"}}
	full := runSuite(t, f, "all", mapRetriever(search), nil)
	full.WriteJSON(f.baseline)
	// The smoke run has no "extra": its miss must not count as a drop or a gain.
	res := runSuite(t, f, "pr", mapRetriever(search), nil)
	if res.ExitCode != ExitPassed {
		t.Errorf("exit %d", res.ExitCode)
	}
	if res.Baseline.Shared != 2 || len(res.Baseline.Removed) != 1 || res.Baseline.Removed[0] != "extra" {
		t.Errorf("baseline diff = %+v", res.Baseline)
	}
	for _, g := range res.Gates {
		if g.Kind == "max_drop" && (!near(g.Baseline, 1) || !near(g.Value, 1)) {
			t.Errorf("gate over shared cases = %+v", g)
		}
	}
}

func TestSuiteKMismatchNotCompared(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	base := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	base.Retrieval.K = 10
	base.WriteJSON(f.baseline)
	res := runSuite(t, f, "pr", mapRetriever(goodSearch), nil)
	for _, g := range res.Gates {
		if g.Kind == "max_drop" && !strings.Contains(g.Note, "k=10") {
			t.Errorf("gate = %+v, want a k mismatch note", g)
		}
	}
}

// routingJudge answers the faithfulness prompt and the accuracy prompt.
type routingJudge struct{}

func (routingJudge) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	if strings.Contains(msgs[0].Content, "atomic factual claims") {
		return &models.MessageResponse{Content: `{"claims": [{"text": "x", "supported": true, "chunk": "deploy.md#1"}, {"text": "y", "supported": false, "chunk": ""}]}`}, nil
	}
	return &models.MessageResponse{Content: `{"accuracy_score": 8, "accuracy_reason": "close"}`}, nil
}

func TestSuiteNightlyWithJudge(t *testing.T) {
	f := newSuiteFixture(t, `golden: GOLDEN
profiles:
  nightly:
    retrieval:
      min: { hit: 0.5 }
    faithfulness:
      min: { score: 0.9 }
    correctness:
      min: { avg_score: 7 }
`)
	var gotHits int
	gen := func(ctx context.Context, q string, hits []Hit) (string, error) {
		gotHits += len(hits)
		return "an answer", nil
	}
	res := runSuite(t, f, "nightly", mapRetriever(goodSearch), func(s *Suite) { s.Generate = gen; s.Judge = routingJudge{} })
	// Case deploy: 1 of 2 claims supported. The other cases did not retrieve
	// deploy.md#1, so the judge's citation of it does not count: 0 of 2.
	if res.Faithfulness == nil || len(res.Faithfulness.Cases) != 3 || !near(res.Faithfulness.Score, 0.5/3) {
		t.Fatalf("faithfulness = %+v", res.Faithfulness)
	}
	if res.Correctness == nil || len(res.Correctness.Cases) != 1 || res.Correctness.AvgScore != 8 {
		t.Fatalf("correctness = %+v (only the case with expected_answer)", res.Correctness)
	}
	if gotHits == 0 {
		t.Error("the generator got no hits")
	}
	// Faithfulness 0.167 is under 0.9.
	if res.ExitCode != ExitFailed {
		t.Errorf("exit %d, want %d", res.ExitCode, ExitFailed)
	}

	cfg, _ := LoadSuiteConfig(f.suite)
	if _, err := (&Suite{Config: cfg, Profile: "nightly", Retriever: mapRetriever(goodSearch)}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "generator") {
		t.Errorf("missing generator = %v", err)
	}
}

func TestSuiteConfigErrors(t *testing.T) {
	f := newSuiteFixture(t, `golden: GOLDEN
profiles:
  bad:
    retrieval:
      min: { hits: 0.9, mrr: -1 }
    faithfulness:
      max_drop: { avg_score: 1 }
  empty: {}
`)
	_, err := LoadSuiteConfig(f.suite)
	if err == nil {
		t.Fatal("invalid suite accepted")
	}
	for _, want := range []string{`unknown metric "hits"`, "mrr must not be negative", `unknown metric "avg_score"`, "profile empty: nothing to run"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error misses %q:\n%v", want, err)
		}
	}
	os.WriteFile(f.suite, []byte("golden: x\nprofiles:\n  pr:\n    retrival: {}\n"), 0o644)
	if _, err := LoadSuiteConfig(f.suite); err == nil || !strings.Contains(err.Error(), "retrival") {
		t.Errorf("misspelled field = %v", err)
	}

	f = newSuiteFixture(t, prSuite)
	cfg, _ := LoadSuiteConfig(f.suite)
	if _, err := (&Suite{Config: cfg, Profile: "nightly"}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "profiles: pr") {
		t.Errorf("unknown profile = %v", err)
	}
	if _, err := (&Suite{Config: cfg, Profile: "pr", Retriever: mapRetriever(goodSearch)}).Run(context.Background()); err == nil || !strings.Contains(err.Error(), "--docs") {
		t.Errorf("check without chunks = %v", err)
	}
}

// One broken judgment in a nightly run is reported and left out; the run
// only fails with an error when more than max_error_rate of the cases fail.
func TestSuiteCaseErrorsWithinBudget(t *testing.T) {
	f := newSuiteFixture(t, `golden: GOLDEN
profiles:
  nightly:
    max_error_rate: 0.34
    retrieval:
      min: { hit: 0.5 }
    faithfulness:
      min: { score: 0.9 }
`)
	j := &countingJudge{bad: "what is the discount cap?"}
	gen := func(ctx context.Context, q string, hits []Hit) (string, error) { return "answer: " + q, nil }
	res := runSuite(t, f, "nightly", mapRetriever(goodSearch), func(s *Suite) { s.Generate = gen; s.Judge = j })
	if res.ExitCode != ExitPassed {
		var out bytes.Buffer
		res.Print(&out)
		t.Fatalf("exit %d\n%s", res.ExitCode, out.String())
	}
	if len(res.Faithfulness.Failed) != 1 || res.Faithfulness.Failed[0] != "discount" {
		t.Errorf("failed = %v", res.Faithfulness.Failed)
	}
	if j.calls.Load() != 4 { // 2 good cases + the bad one twice
		t.Errorf("judge called %d times, want a retry of the broken case", j.calls.Load())
	}
	if !strings.Contains(res.Markdown(), "1 cases failed after a retry") {
		t.Errorf("markdown:\n%s", res.Markdown())
	}

	cfg, _ := LoadSuiteConfig(f.suite)
	zero := 0.0
	p := cfg.Profiles["nightly"]
	p.MaxErrorRate = &zero
	cfg.Profiles["nightly"] = p
	if _, err := (&Suite{Config: cfg, Profile: "nightly", Retriever: mapRetriever(goodSearch), Generate: gen, Judge: &countingJudge{bad: "what is the discount cap?"}}).Run(context.Background()); err == nil {
		t.Error("strict profile passed with a broken judgment")
	}
}

// A baseline taken with another judge is not compared: the scores moved
// because of the model, not the pipeline.
func TestSuiteComponentsChangeSkipsMaxDrop(t *testing.T) {
	f := newSuiteFixture(t, prSuite)
	withJudge := func(name string) func(*Suite) {
		return func(s *Suite) { s.Components = map[string]string{"retriever": "keyword", "chunker": name} }
	}
	base := runSuite(t, f, "pr", mapRetriever(goodSearch), withJudge("paragraphs"))
	base.WriteJSON(f.baseline)
	worse := map[string][]string{"how do I deploy?": {"rules.md#0", "deploy.md#1"}, "what is the discount cap?": {"rules.md#0"}}

	res := runSuite(t, f, "pr", mapRetriever(worse), withJudge("MarkdownChunker:1500:0"))
	if res.ExitCode != ExitPassed {
		t.Fatalf("exit %d: a chunker change must not count as a drop", res.ExitCode)
	}
	for _, g := range res.Gates {
		if g.Kind == "max_drop" && !strings.Contains(g.Note, "chunker paragraphs, this run MarkdownChunker:1500:0") {
			t.Errorf("gate = %+v", g)
		}
	}
	if res.Components["chunker"] != "MarkdownChunker:1500:0" {
		t.Errorf("components not saved: %v", res.Components)
	}
	// Same components: the drop counts.
	if res := runSuite(t, f, "pr", mapRetriever(worse), withJudge("paragraphs")); res.ExitCode != ExitFailed {
		t.Errorf("exit %d with the same components", res.ExitCode)
	}
}
