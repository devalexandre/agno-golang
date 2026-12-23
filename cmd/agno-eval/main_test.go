package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/eval"
)

// project writes a small RAG project and chdirs into it.
func project(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"docs/deploy.md":  "# Deploy\n\nRun make deploy to publish the service to Cloud Run.\n\nRollbacks use make rollback.",
		"docs/billing.md": "# Billing\n\nDiscounts are capped at 10 percent per order.",
		"evals/golden.yaml": `name: demo
k: 3
cases:
  - id: deploy
    query: how do I deploy the service?
    relevant: [{id: "deploy.md#1", grade: 3}]
    tags: [smoke]
  - id: discount
    query: what is the discount cap per order?
    relevant: [{id: "billing.md#1"}]
    tags: [smoke]
`,
		"evals/suite.yaml": `golden: evals/golden.yaml
baseline: evals/baseline.json
setup:
  docs: docs
  retriever: { type: keyword }
profiles:
  pr:
    tags: [smoke]
    check_golden: true
    retrieval:
      min: { hit: 0.9, mrr: 0.8 }
      max_drop: { mrr: 0.05 }
  nightly:
    retrieval:
      min: { hit: 0.5 }
    faithfulness:
      min: { score: 0.8 }
`,
	}
	for name, text := range files {
		path := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	wd, _ := os.Getwd()
	os.Chdir(dir)
	t.Cleanup(func() { os.Chdir(wd) })
	return dir
}

func cli(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestCLIFlow(t *testing.T) {
	dir := project(t)

	// Not locked yet: check asks for review.
	if code, out, _ := cli(t, "check"); code != eval.ExitNeedsReview || !strings.Contains(out, "unlocked") {
		t.Fatalf("check before lock: %d\n%s", code, out)
	}
	if code, out, errOut := cli(t, "lock"); code != 0 || !strings.Contains(out, "locked 2 chunks of 2 cases") {
		t.Fatalf("lock: %d %s %s", code, out, errOut)
	}
	if code, out, _ := cli(t, "check"); code != 0 {
		t.Fatalf("check after lock: %d\n%s", code, out)
	}

	code, out, errOut := cli(t, "run", "--json", "out.json", "--markdown", "out.md")
	if code != eval.ExitPassed {
		t.Fatalf("run: %d\n%s%s", code, out, errOut)
	}
	if !strings.Contains(out, "Profile pr: PASSED") {
		t.Errorf("report:\n%s", out)
	}
	if md, _ := os.ReadFile("out.md"); !strings.Contains(string(md), "✅ RAG eval `pr`") {
		t.Errorf("markdown:\n%s", md)
	}
	if code, out, errOut := cli(t, "baseline", "--from", "out.json"); code != 0 || !strings.Contains(out, "evals/baseline.json updated") {
		t.Fatalf("baseline: %d %s %s", code, out, errOut)
	}

	// JSON to stdout only.
	code, out, _ = cli(t, "run", "--json", "-")
	var res eval.SuiteResult
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != 0 || res.Baseline == nil || res.Baseline.Shared != 2 {
		t.Fatalf("run --json -: %d %v\n%s", code, err, out)
	}

	// Editing a cited paragraph: exit 3 even though retrieval still passes.
	os.WriteFile(filepath.Join(dir, "docs/billing.md"), []byte("# Billing\n\nDiscounts are capped at 15 percent per order."), 0o644)
	if code, out, _ := cli(t, "run"); code != eval.ExitNeedsReview || !strings.Contains(out, "billing.md#1") {
		t.Fatalf("run after edit: %d\n%s", code, out)
	}
	if code, _, _ := cli(t, "check"); code != eval.ExitNeedsReview {
		t.Errorf("check after edit: %d", code)
	}
	// A failed run cannot become the baseline.
	cli(t, "run", "--json", "bad.json")
	if code, _, errOut := cli(t, "baseline", "--from", "bad.json"); code != eval.ExitError || !strings.Contains(errOut, "did not pass") {
		t.Errorf("baseline from failed run: %d %s", code, errOut)
	}
}

func TestCLINewCase(t *testing.T) {
	project(t)
	code, out, errOut := cli(t, "new-case", "how do I roll back a deploy?", "--k", "2")
	if code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	for _, want := range []string{"Top 2 chunks", `# - { id: "deploy.md#`, "- id: how-do-i-roll-back-a", `query: "how do I roll back a deploy?"`, "agno-eval lock"} {
		if !strings.Contains(out, want) {
			t.Errorf("output misses %q:\n%s", want, out)
		}
	}
	// Every chunk stays commented, so pasting without reading adds nothing.
	for _, line := range strings.Split(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "- { id:") {
			t.Errorf("uncommented relevant line: %q", line)
		}
	}
	if code, _, _ := cli(t, "new-case"); code != eval.ExitError {
		t.Errorf("new-case without a question: %d", code)
	}
}

func TestCLIErrors(t *testing.T) {
	project(t)
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"frobnicate"}, "unknown command"},
		{[]string{"run", "--profile", "weekly"}, `no profile "weekly"`},
		{[]string{"run", "--suite", "missing.yaml"}, "missing.yaml"},
		{[]string{"run", "--profile", "nightly"}, "setup.generator is required"},
		{[]string{"run", "--json", "-", "--markdown", "-"}, "cannot both"},
		{[]string{"baseline"}, "needs --from"},
		{[]string{"lock", "--docs", "nowhere"}, "not a directory"},
	}
	for _, c := range cases {
		code, _, errOut := cli(t, c.args...)
		if code != eval.ExitError || !strings.Contains(errOut, c.want) {
			t.Errorf("%v: exit %d, stderr %q, want %q", c.args, code, errOut, c.want)
		}
	}
	if code, _, errOut := cli(t); code != eval.ExitError || !strings.Contains(errOut, "Commands:") {
		t.Errorf("no args: %d %s", code, errOut)
	}
	if code, _, _ := cli(t, "run", "-h"); code != 0 {
		t.Errorf("run -h: %d", code)
	}
}

func TestSlug(t *testing.T) {
	if got := slug("Como faço o deploy?"); got != "como-faço-o-deploy" {
		t.Errorf("slug = %q", got)
	}
	if slug("???") != "new-case" {
		t.Error("empty slug")
	}
}

// countingSource counts how many times the docs are read.
type countingSource struct {
	n     int
	inner eval.ChunkSource
}

func (c *countingSource) Chunks(ctx context.Context) (map[string]string, error) {
	c.n++
	return c.inner.Chunks(ctx)
}

func TestKeywordRetrieverReadsOnce(t *testing.T) {
	dir := project(t)
	src := &countingSource{inner: eval.FromDir(filepath.Join(dir, "docs"), eval.SplitParagraphs)}
	r := &keywordRetriever{src: src}
	for i := 0; i < 5; i++ {
		if _, err := r.Retrieve(context.Background(), "deploy", 3); err != nil {
			t.Fatal(err)
		}
	}
	if src.n != 1 {
		t.Errorf("docs read %d times, want 1", src.n)
	}
}

func TestStrategyChunker(t *testing.T) {
	project(t)
	setup := &eval.SuiteSetup{Docs: "docs", Chunker: &eval.ChunkerSetup{Strategy: "MarkdownChunker", Size: 2000}}
	src, err := chunkSource(setup)
	if err != nil {
		t.Fatal(err)
	}
	chunks, err := src.Chunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := chunks["deploy.md_chunk_0"]; !ok {
		t.Errorf("chunk IDs = %v, want the strategy's own", chunks)
	}
	setup.ChunkIDs = "path#n"
	src, _ = chunkSource(setup)
	if chunks, _ := src.Chunks(context.Background()); chunks["deploy.md#0"] == "" {
		t.Errorf("path#n not applied: %v", chunks)
	}
	setup.Chunker.Strategy = "NoSuchChunker"
	if _, err := chunkSource(setup); err == nil {
		t.Error("unknown strategy accepted")
	}
}

func TestModelSetupErrors(t *testing.T) {
	if _, err := buildModel("judge", &eval.ModelSetup{Provider: "anthropic", NumCtx: 8192}); err == nil || !strings.Contains(err.Error(), "num_ctx only applies to the ollama") {
		t.Errorf("num_ctx on anthropic = %v", err)
	}
	if _, err := buildModel("judge", &eval.ModelSetup{Provider: "ollama", Model: "qwen3.5:9b", NumCtx: 8192}); err != nil {
		t.Errorf("ollama with num_ctx = %v", err)
	}
}

func TestComponents(t *testing.T) {
	s := &eval.SuiteSetup{
		Retriever: &eval.RetrieverSetup{Type: "qdrant", Collection: "docs", Search: "hybrid"},
		Embedder:  &eval.ModelSetup{Provider: "ollama", Model: "nomic-embed-text"},
		Generator: &eval.GeneratorSetup{ModelSetup: eval.ModelSetup{Provider: "ollama", Model: "qwen3.5:4b"}},
		Judge:     &eval.ModelSetup{Provider: "anthropic"},
	}
	got := components(s, eval.Profile{Faithfulness: &eval.Gate{}})
	want := map[string]string{"retriever": "qdrant:docs:hybrid", "embedder": "ollama:nomic-embed-text", "chunker": "paragraphs", "generator": "ollama:qwen3.5:4b", "judge": "anthropic:claude-opus-5-5"}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("components[%s] = %q, want %q", k, got[k], v)
		}
	}
	if _, ok := components(s, eval.Profile{Retrieval: &eval.RetrievalGate{}})["judge"]; ok {
		t.Error("a retrieval-only profile records the judge")
	}
}

func TestColorFlag(t *testing.T) {
	var buf bytes.Buffer
	for mode, want := range map[string]bool{"": false, "auto": false, "always": true, "never": false} {
		c := common{color: mode}
		got, err := c.useColor(&buf)
		if err != nil || got != want {
			t.Errorf("--color %q = %v, %v; want %v", mode, got, err, want)
		}
	}
	if _, err := (&common{color: "yes"}).useColor(&buf); err == nil {
		t.Error("--color yes: want an error")
	}
}
