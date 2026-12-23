package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"

	"github.com/devalexandre/agno-golang/agno/eval"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/anthropic"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
)

// RAG evaluation with the agno/eval package: a golden set of questions with
// the chunks that answer them, a lock that notices when those chunks change,
// retrieval metrics, and optionally answers judged by a model.
//
//	go run ./cookbook/eval/rag                                  # retrieval only, no model needed
//	go run ./cookbook/eval/rag -judge                           # qwen3.5:4b answers, qwen3.5:9b judges
//	go run ./cookbook/eval/rag -judge -judge-provider anthropic # answers on Ollama, Claude Opus judges
//
// The same files run in CI through the CLI; see suite.yaml.
func main() {
	judge := flag.Bool("judge", false, "also generate answers and judge their faithfulness")
	model := flag.String("model", "qwen3.5:4b", "Ollama model that answers")
	judgeProvider := flag.String("judge-provider", "ollama", "ollama, or anthropic (reads ANTHROPIC_API_KEY)")
	judgeModel := flag.String("judge-model", "", "judge model; default qwen3.5:9b on Ollama, claude-opus-5-5 on Anthropic. Use a stronger model than -model")
	flag.Parse()
	ctx := context.Background()

	_, file, _, _ := runtime.Caller(0)
	dir := filepath.Dir(file)

	// 1. The golden set: questions and the chunks that answer them.
	golden, err := eval.LoadGoldenSet(filepath.Join(dir, "golden.yaml"))
	if err != nil {
		log.Fatal(err)
	}

	// 2. The chunks, split the way the indexer splits them. Here, one chunk
	// per paragraph, named "file#n".
	chunks := eval.FromDir(filepath.Join(dir, "docs"), eval.SplitParagraphs)

	// 3. Lock the cited chunks, then check them. In a real project the lock
	// is committed, and check fails CI when a cited paragraph is edited.
	lock, err := eval.LockGolden(ctx, golden, chunks)
	if err != nil {
		log.Fatal(err)
	}
	report, err := eval.CheckGolden(ctx, golden, lock, chunks)
	if err != nil {
		log.Fatal(err)
	}
	report.Print(os.Stdout)
	fmt.Println()

	// 4. Retrieval metrics. The keyword retriever needs no database; swap in
	// eval.FromVectorDB(db) or eval.FromKnowledge(k) for a real index.
	all, err := chunks.Chunks(ctx)
	if err != nil {
		log.Fatal(err)
	}
	retriever := eval.KeywordRetriever(all)
	retrieval := &eval.RetrievalEval{
		Name:         "handbook",
		Retriever:    retriever,
		Golden:       golden,
		PrintSummary: true,
	}
	if _, err := retrieval.Run(ctx); err != nil {
		log.Fatal(err)
	}

	if !*judge {
		fmt.Println("\nRun with -judge to also judge generated answers (add -judge-provider anthropic for Claude Opus).")
		return
	}

	// 5. Faithfulness: does every claim of the answer come from the chunks?
	// num_ctx keeps Ollama from cutting long prompts silently.
	numCtx := models.WithClientParams(map[string]interface{}{"num_ctx": 8192})
	llm, err := ollama.NewOllamaChat(models.WithID(*model), numCtx)
	if err != nil {
		log.Fatal(err)
	}
	// A stronger model judges the one that answers.
	var judgeLLM eval.Judge
	switch *judgeProvider {
	case "anthropic":
		if *judgeModel == "" {
			*judgeModel = "claude-opus-5-5"
		}
		claude, err := anthropic.NewAnthropic(models.WithID(*judgeModel))
		if err != nil {
			log.Fatal(err)
		}
		// Claude models reject sampling parameters; WithoutSampling drops
		// the temperature the judge would send.
		judgeLLM = eval.WithoutSampling(claude)
	case "ollama":
		if *judgeModel == "" {
			*judgeModel = "qwen3.5:9b"
		}
		if judgeLLM, err = ollama.NewOllamaChat(models.WithID(*judgeModel), numCtx); err != nil {
			log.Fatal(err)
		}
	default:
		log.Fatalf("unknown -judge-provider %q: want ollama or anthropic", *judgeProvider)
	}
	fmt.Println()
	faith := &eval.FaithfulnessEval{
		Name:         "handbook",
		Retriever:    retriever,
		Generate:     eval.ModelGenerator(llm, ""),
		Judge:        judgeLLM,
		Golden:       golden,
		Tags:         []string{"smoke"},
		MaxErrorRate: 0.25, // one of the four smoke cases may fail after a retry
		PrintSummary: true,
	}
	if _, err := faith.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
