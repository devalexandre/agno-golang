# Evaluations

`agno/eval` measures agents and RAG pipelines. It has two groups of evaluations:

| Evaluation | Measures | Needs a model |
|---|---|---|
| `AccuracyEval` | an agent's answer against the expected one, scored 1–10 by a judge | yes |
| `ReliabilityEval` | whether the agent called the tools it should | no |
| `PerformanceEval` | latency and memory over many runs | no |
| `RetrievalEval` | whether the search returns the chunks that answer each question | no |
| `FaithfulnessEval` | whether every claim of the answer comes from the retrieved chunks | yes |
| `Suite` | gates over all of them, compared with the last passed run, for CI | depends on the profile |

This page covers the RAG evaluations and the `agno-eval` CLI. A runnable example is in [cookbook/eval/rag](../../cookbook/eval/rag).

## Why three questions

A RAG answer can go wrong in three places, and each needs its own measure:

1. **Retrieval**: the search did not bring the chunk with the answer. Nothing later can fix it.
2. **Faithfulness**: the chunks were there, but the model added things they do not say.
3. **Correctness**: the answer is faithful to the chunks but does not answer the question.

`RetrievalEval` needs no model, so it is cheap enough to run on every pull request. Faithfulness and correctness call a judge, so they usually run nightly.

## The golden set

A golden set is a YAML file of questions people ask, each with the IDs of the chunks that answer it:

```yaml
name: handbook
k: 5                       # default cutoff for the metrics
cases:
  - id: deploy-staging     # unique, stable: the baseline compares by id
    query: how do I deploy the service to staging?
    relevant:
      - { id: "deploy.md#1", grade: 3 }   # 3 answers it fully
      - { id: "deploy.md#2", grade: 1 }   # 1 helps a little
    expected_answer: Run make deploy.     # optional, enables correctness
    tags: [smoke, deploy]
```

`grade` goes from 0 to 3 and defaults to 1. It only changes NDCG; for the other metrics any grade above 0 counts as relevant. `LoadGoldenSet` reports every problem at once: duplicate ids, a case with no relevant chunk, a grade out of range, a misspelled field.

### Chunk IDs must be stable

The metrics compare the IDs the search returns with the IDs in the golden set, so the indexer must store a deterministic `Document.ID`. agno's chunkers already do: a chunk of document `docs/deploy.md` is `docs/deploy.md_chunk_0`, `docs/deploy.md_chunk_1`, and so on, as long as the document has an ID. `RetrievalEval` fails with an error when a result has an empty ID.

## Metrics

For each case, with the top `k` results:

| Metric | Meaning |
|---|---|
| `hit` (hit@k) | 1 if any relevant chunk is in the top k |
| `recall` (recall@k) | share of the relevant chunks that are in the top k |
| `mrr` (MRR) | 1 / rank of the first relevant chunk, 0 if none |
| `ndcg` (NDCG@k) | ranking quality using the grades: gain 2^g − 1, discount log2(rank + 1) |

The result averages them over the cases and lists the misses with what the search returned instead.

```go
r := &eval.RetrievalEval{
    Retriever:    eval.FromKnowledge(kb),   // or eval.FromVectorDB(db)
    Golden:       golden,
    K:            5,
    Tags:         []string{"smoke"},
    PrintSummary: true,
}
res, err := r.Run(ctx)
```

`eval.KeywordRetriever(chunks)` is a BM25 search in memory. It needs no database, which is useful in examples, in tests, and as a floor to compare a vector store with. It ignores case and accents, so "configuração" matches "configuracao".

A case whose search fails is tried once more. If it still fails, it is kept in the result with `Error` set and left out of the metrics. `MaxErrorRate` says how many such cases are allowed before `Run` returns an error; 0 stops at the first one.

## The lock: noticing when the documents change

When someone edits a paragraph the golden set cites, the case may no longer be right, while the metrics still look fine. `golden.lock` stores a SHA-256 of each cited chunk, with whitespace normalized:

```sh
agno-eval lock    # writes golden.lock next to golden.yaml; commit it
agno-eval check   # exit 3 if a cited chunk needs review
```

`check` puts each cited chunk in one of these states:

| State | Meaning | What to do |
|---|---|---|
| `ok` | same ID, same text | nothing |
| `changed` | same ID, different text | reread the case; update it and lock again |
| `moved` | the same text now has another ID in the same file (a paragraph was inserted above it) | replace the ID with the suggested one |
| `missing` | the ID and the text are gone | find the new chunk or drop the case |
| `unlocked` | cited but not in the lock yet | run `lock` |

Only whitespace changes keep the hash. A changed word changes it. When the old text exists only in another file, such as a repeated "contact support" paragraph, the chunk is `changed` or `missing`, and the report notes where the old text is as a hint.

The lock reads the chunks with the same chunker as the indexer, from a `ChunkSource`:

| Source | Chunk names |
|---|---|
| `eval.FromDirStrategy(root, strategy)` | the strategy's own, as the indexer stores them: `path_chunk_n` for the base chunkers, `path_n` from 1 for `PageChunker` |
| `eval.FromDir(root, eval.SplitParagraphs)` | `path#n`, or `path_chunk_n` with `eval.WithChunkID(eval.AgnoChunkID)` |

`FromDirStrategy` returns the strategy's errors instead of reporting every chunk as missing. It refuses `AgenticChunker` and `SemanticChunker`: they split with a model or embeddings and do not split the same text the same way twice, so the lock would report changes that did not happen. `ChunkerFromStrategy` still works but is deprecated, because it drops the strategy's errors.

## Faithfulness

`FaithfulnessEval` retrieves the chunks, asks a `Generator` for the answer, then asks the judge to break the answer into claims and say which chunk supports each:

```json
{"claims": [{"text": "Run make deploy", "supported": true, "chunk": "deploy.md#1"}]}
```

The score of a case is supported claims divided by claims. A claim counts as supported only when the judge cites a chunk that was in the context: one that cites a chunk that was not retrieved, or cites no chunk at all, counts as unsupported. Small judges often say "supported" without a source exactly where the answer invents things. An answer with no factual claims, such as "I don't know", scores 1. A judge that returns no JSON, broken JSON or an empty response is an error, not a score: the case is tried once more and then kept with `Error` set, as in retrieval.

```go
f := &eval.FaithfulnessEval{
    Retriever: retriever,
    Generate:  eval.ModelGenerator(model, ""),   // or your own RAG agent
    Judge:     judge,
    Golden:    golden,
}
```

Any agno model can be the judge. Use a stronger model than the one that answers, for example qwen3.5:4b that answers and qwen3.5:9b or Claude Opus that judges. A model judging its own answers is too lenient. Claude models reject sampling parameters, so wrap them with `eval.WithoutSampling`:

```go
claude, _ := anthropic.NewAnthropic(models.WithID("claude-opus-5-5")) // reads ANTHROPIC_API_KEY
judge := eval.WithoutSampling(claude)
```

## Correctness

In a suite, cases with `expected_answer` are also scored by `AccuracyEval`, on the same answer the faithfulness judge saw. The metric is `avg_score`, from 1 to 10.

## The suite

`suite.yaml` groups the evaluations into profiles with limits:

```yaml
golden: evals/golden.yaml
baseline: evals/baseline.json

setup:                      # how the CLI builds the components
  docs: docs
  chunker:   { strategy: MarkdownChunker, size: 1500 }
  chunk_ids: agno           # path_chunk_n, like agno's chunkers
  retriever: { type: qdrant, host: localhost, port: 6334, collection: docs, search: hybrid }
  embedder:  { provider: ollama, model: nomic-embed-text, dimensions: 768 }
  generator: { provider: ollama, model: qwen3.5:4b, num_ctx: 8192 }
  judge:     { provider: anthropic, model: claude-opus-5-5 }

profiles:
  pr:
    tags: [smoke]
    check_golden: true
    retrieval:
      k: 5
      min:      { hit: 0.90, mrr: 0.70 }
      max_drop: { hit: 0.02, mrr: 0.03 }
  nightly:
    check_golden: true
    max_error_rate: 0.1
    retrieval:
      min: { hit: 0.85, ndcg: 0.70 }
    faithfulness:
      min: { score: 0.85 }
    correctness:
      min: { avg_score: 7 }
```

- `min` fails the run when a metric is below the limit.
- `max_drop` fails the run when a metric fell more than the limit from the baseline. Only the cases both runs have are compared, so adding or removing cases does not count as a drop. A baseline taken with a different `k` is not compared.
- `check_golden` runs the lock check first. A golden set that needs review wins over everything else: the metrics of a stale golden set are not reliable.
- `max_error_rate` (default 0.1) is the share of cases of each evaluation that may fail after a retry, such as a judge timeout or broken JSON. They are listed in the report and left out of the metrics and of the baseline comparison. Above it the run exits with 2.
- The result records the components that produced it: retriever, embedder, chunker, generator and judge. `max_drop` does not compare with a baseline taken with different ones, because a new judge changes the scores without the pipeline getting worse.
- `num_ctx` sets Ollama's context window. Its default is small and it cuts long prompts silently, so the judge would score without seeing every chunk. Use the smallest window that fits the instructions, k chunks and the answer: a larger one takes more GPU memory, and on a 6 GB card 16384 already pushes a 4B model partly onto the CPU.

Metric names: retrieval `hit`, `recall`, `mrr`, `ndcg`; faithfulness `score`; correctness `avg_score`.

Providers for `generator` and `judge`: `ollama`, `anthropic` (key from `ANTHROPIC_API_KEY`, default model `claude-opus-5-5`) and `openai` (key from `OPENAI_API_KEY`). The embedder supports `ollama`. Retrievers: `keyword` (in memory, over `setup.docs`) and `qdrant`. For anything else, build an `eval.Suite` in Go: `setup` only matters to the CLI.

### Exit codes

| Code | Meaning |
|---|---|
| 0 | every gate passed |
| 1 | a metric is below `min` or dropped more than `max_drop` |
| 2 | the run failed: invalid YAML, the database or the judge did not answer |
| 3 | the golden set needs review |

## The CLI

```sh
go install github.com/devalexandre/agno-golang/cmd/agno-eval@latest

agno-eval lock                         # fingerprint the cited chunks
agno-eval check                        # exit 3 if any changed
agno-eval run --profile pr             # text report
agno-eval run --profile pr --json out.json --markdown out.md
agno-eval baseline --from out.json     # promote a passed run
agno-eval new-case "how do I roll back?"
```

Every command takes `--suite` (default `evals/suite.yaml`), `--golden`, `--docs` and `--color` (`auto`, `always`, `never`): the report has colors and a bar per metric on a terminal, plain text elsewhere, and `NO_COLOR` turns colors off. A path of `-` writes to standard output. `baseline` refuses a run that did not pass.

`new-case` shows the top 10 chunks for a question and prints a case to paste into the golden set, with every chunk commented out: uncomment the ones that answer the question. A golden set copied from what the search returns today would always score a hit.

### In CI

```yaml
# .github/workflows/rag-eval.yml
on: pull_request
jobs:
  rag-eval:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with: { go-version: stable }
      - run: go run github.com/devalexandre/agno-golang/cmd/agno-eval@latest run --profile pr --markdown report.md
      - if: always()
        run: cat report.md >> "$GITHUB_STEP_SUMMARY"
```

The `pr` profile with the keyword or a local retriever needs no secrets. A nightly job that judges with Claude needs `ANTHROPIC_API_KEY` as a secret. After a release you are happy with, run `agno-eval run --json out.json` and `agno-eval baseline --from out.json`, then commit the baseline.
