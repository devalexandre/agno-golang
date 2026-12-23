// Keyword, vector and hybrid search in Qdrant, side by side.
//
// Keyword search ranks chunks with BM25 over Qdrant's full-text index, so an
// exact term such as an error code or a field name is found even when the
// embedding misses it. Hybrid search fuses both lists with Reciprocal Rank
// Fusion.
//
// Needs Qdrant and Ollama with nomic-embed-text:
//
//	docker run -d -p 6333:6333 -p 6334:6334 qdrant/qdrant
//	ollama pull nomic-embed-text
//	go run ./cookbook/vectordb/qdrant_hybrid
package main

import (
	"context"
	"flag"
	"fmt"
	"log"

	"github.com/devalexandre/agno-golang/agno/document"
	"github.com/devalexandre/agno-golang/agno/embedder"
	"github.com/devalexandre/agno-golang/agno/vectordb"
	"github.com/devalexandre/agno-golang/agno/vectordb/qdrant"
)

var docs = []*document.Document{
	{ID: "1", Content: "Set MaxRetries on the model to retry a request that failed with a network error."},
	{ID: "2", Content: "When the provider answers ERR_RATE_LIMIT, wait for the Retry-After header before calling again."},
	{ID: "3", Content: "Agents keep the conversation in session storage, so a new run sees earlier messages."},
	{ID: "4", Content: "A team leader delegates each task to the member whose role fits it best."},
	{ID: "5", Content: "Configuração de sessão: o histórico fica salvo no banco escolhido."},
	{ID: "6", Content: "Workflows run steps in order; a parallel step runs its children at the same time."},
}

func main() {
	host := flag.String("host", "localhost", "Qdrant host")
	port := flag.Int("port", 6334, "Qdrant gRPC port")
	flag.Parse()
	ctx := context.Background()

	emb := embedder.NewOllamaEmbedder(
		embedder.WithOllamaModel("nomic-embed-text", 768),
		embedder.WithOllamaHost("http://localhost:11434"),
	)
	db, err := qdrant.NewQdrant(qdrant.QdrantConfig{
		Host:       *host,
		Port:       *port,
		Collection: "hybrid_demo",
		Embedder:   emb,
		SearchType: vectordb.SearchTypeHybrid,
		// HybridVectorWeight: 0.5, // default 0.7: vector 70%, keyword 30%
	})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	// Start clean. Create also builds the full-text index on "content".
	if err := db.Drop(ctx); err != nil {
		log.Fatal(err)
	}
	if err := db.Create(ctx); err != nil {
		log.Fatal(err)
	}
	defer db.Drop(ctx)
	if err := db.Upsert(ctx, docs, nil); err != nil {
		log.Fatal(err)
	}

	for _, q := range []string{
		"what does ERR_RATE_LIMIT mean?", // exact code: keyword finds it
		"how do I remember earlier messages?",
		"configuracao de sessao", // no accents: the index folds them
	} {
		fmt.Printf("\n%q\n", q)
		show(ctx, "keyword", db.KeywordSearch, q)
		show(ctx, "vector ", db.VectorSearch, q)
		show(ctx, "hybrid ", db.HybridSearch, q)
	}
}

type searchFunc func(ctx context.Context, query string, limit int, filters map[string]interface{}) ([]*vectordb.SearchResult, error)

func show(ctx context.Context, name string, search searchFunc, query string) {
	results, err := search(ctx, query, 2, nil)
	if err != nil {
		log.Fatalf("%s: %v", name, err)
	}
	fmt.Printf("  %s", name)
	if len(results) == 0 {
		fmt.Print("  (nothing)")
	}
	for _, r := range results {
		fmt.Printf("  [%s %.2f]", r.Document.ID, r.Score)
	}
	fmt.Println()
}
