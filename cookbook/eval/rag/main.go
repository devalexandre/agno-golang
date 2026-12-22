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
//	go run ./cookbook/eval/rag -judge                           # answers and judge on Ollama
//	go run ./cookbook/eval/rag -judge -judge-provider anthropic # answers on Ollama, Claude Opus judges
//
// The same files run in CI through the CLI; see suite.yaml.
func main() {
	judge := flag.Bool("judge", false, "also generate answers and judge their faithfulness")
	model := flag.String("model", "llama3.1:8b", "Ollama model that answers (and judges, with -judge-provider ollama)")
	judgeProvider := flag.String("judge-provider", "ollama", "ollama, or anthropic (reads ANTHROPIC_API_KEY)")
	judgeModel := flag.String("judge-model", "claude-opus-5-5", "Claude model, with -judge-provider anthropic")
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
	llm, err := ollama.NewOllamaChat(models.WithID(*model))
	if err != nil {
		log.Fatal(err)
	}
	var judgeLLM eval.Judge = llm
	if *judgeProvider == "anthropic" {
		// A stronger model judges a smaller one. Claude models reject
		// sampling parameters, so WithoutSampling drops the temperature
		// the judge would send.
		claude, err := anthropic.NewAnthropic(models.WithID(*judgeModel))
		if err != nil {
			log.Fatal(err)
		}
		judgeLLM = eval.WithoutSampling(claude)
	}
	fmt.Println()
	faith := &eval.FaithfulnessEval{
		Name:         "handbook",
		Retriever:    retriever,
		Generate:     eval.ModelGenerator(llm, ""),
		Judge:        judgeLLM,
		Golden:       golden,
		Tags:         []string{"smoke"},
		PrintSummary: true,
	}
	if _, err := faith.Run(ctx); err != nil {
		log.Fatal(err)
	}
}
