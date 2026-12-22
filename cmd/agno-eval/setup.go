package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/devalexandre/agno-golang/agno/embedder"
	"github.com/devalexandre/agno-golang/agno/eval"
	"github.com/devalexandre/agno-golang/agno/knowledge/chunking"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/anthropic"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
	openai "github.com/devalexandre/agno-golang/agno/models/openai/chat"
	"github.com/devalexandre/agno-golang/agno/vectordb"
	"github.com/devalexandre/agno-golang/agno/vectordb/qdrant"
)

// chunkSource reads setup.docs with the same chunker the indexer used.
func chunkSource(s *eval.SuiteSetup) (eval.ChunkSource, error) {
	if s == nil || s.Docs == "" {
		return nil, errors.New("no documents: set setup.docs in the suite or pass --docs")
	}
	if st, err := os.Stat(s.Docs); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("docs %s is not a directory", s.Docs)
	}
	chunk := eval.SplitParagraphs
	if s.Chunker != nil && s.Chunker.Strategy != "" {
		strategy, err := chunking.NewStrategy(chunking.StrategyType(s.Chunker.Strategy), chunking.StrategyOptions{
			ChunkSize: s.Chunker.Size, Overlap: s.Chunker.Overlap,
		})
		if err != nil {
			return nil, fmt.Errorf("setup.chunker: %w", err)
		}
		chunk = eval.ChunkerFromStrategy(strategy)
	}
	var opts []eval.DirOption
	switch s.ChunkIDs {
	case "", "path#n":
	case "agno":
		opts = append(opts, eval.WithChunkID(eval.AgnoChunkID))
	default:
		return nil, fmt.Errorf(`setup.chunk_ids is %q; want "path#n" or "agno"`, s.ChunkIDs)
	}
	if len(s.Extensions) > 0 {
		opts = append(opts, eval.WithExtensions(s.Extensions...))
	}
	return eval.FromDir(s.Docs, chunk, opts...), nil
}

// retriever builds setup.retriever.
func retriever(s *eval.SuiteSetup) (eval.Retriever, error) {
	if s == nil || s.Retriever == nil {
		return nil, errors.New("no retriever: set setup.retriever in the suite (type keyword or qdrant)")
	}
	r := s.Retriever
	switch r.Type {
	case "keyword":
		src, err := chunkSource(s)
		if err != nil {
			return nil, err
		}
		return keywordRetriever{src}, nil
	case "qdrant":
		if r.Collection == "" {
			return nil, errors.New("setup.retriever: qdrant needs a collection")
		}
		emb, err := buildEmbedder(s.Embedder)
		if err != nil {
			return nil, err
		}
		host, port := r.Host, r.Port
		if host == "" {
			host = "localhost"
		}
		if port == 0 {
			port = 6334
		}
		db, err := qdrant.NewQdrant(qdrant.QdrantConfig{
			Host: host, Port: port, Collection: r.Collection, Embedder: emb,
			SearchType: vectordb.SearchType(r.Search), Distance: vectordb.DistanceCosine,
		})
		if err != nil {
			return nil, err
		}
		return eval.FromVectorDB(db), nil
	default:
		return nil, fmt.Errorf(`setup.retriever.type is %q; want "keyword" or "qdrant"`, r.Type)
	}
}

// keywordRetriever reads the chunks on first use, so commands that fail
// earlier do not read the docs.
type keywordRetriever struct{ src eval.ChunkSource }

func (k keywordRetriever) Retrieve(ctx context.Context, q string, limit int) ([]eval.Hit, error) {
	chunks, err := k.src.Chunks(ctx)
	if err != nil {
		return nil, err
	}
	return eval.KeywordRetriever(chunks).Retrieve(ctx, q, limit)
}

func buildEmbedder(m *eval.ModelSetup) (embedder.Embedder, error) {
	if m == nil {
		return nil, errors.New("setup.embedder is required by the qdrant retriever")
	}
	if m.Provider != "ollama" {
		return nil, fmt.Errorf(`setup.embedder.provider is %q; the CLI supports "ollama" (use the agno/eval package for other providers)`, m.Provider)
	}
	var opts []func(*embedder.OllamaEmbedder)
	if m.Host != "" {
		opts = append(opts, embedder.WithOllamaHost(m.Host))
	}
	if m.Model != "" {
		dims := m.Dimensions
		if dims == 0 {
			dims = 768
		}
		opts = append(opts, embedder.WithOllamaModel(m.Model, dims))
	}
	return embedder.NewOllamaEmbedder(opts...), nil
}

// DefaultAnthropicModel is the Claude model used when setup names none.
const DefaultAnthropicModel = "claude-opus-5-5"

func buildModel(name string, m *eval.ModelSetup) (eval.Judge, error) {
	if m == nil {
		return nil, fmt.Errorf("setup.%s is required by this profile", name)
	}
	var opts []models.OptionClient
	if m.Model != "" {
		opts = append(opts, models.WithID(m.Model))
	}
	if m.Host != "" {
		opts = append(opts, models.WithBaseURL(m.Host))
	}
	switch m.Provider {
	case "ollama":
		return ollama.NewOllamaChat(opts...)
	case "anthropic":
		// Reads ANTHROPIC_API_KEY. Claude models reject sampling parameters,
		// so the judge's temperature is dropped.
		if os.Getenv("ANTHROPIC_API_KEY") == "" {
			return nil, fmt.Errorf("setup.%s: the anthropic provider reads its key from ANTHROPIC_API_KEY, which is empty", name)
		}
		if m.Model == "" {
			opts = append(opts, models.WithID(DefaultAnthropicModel))
		}
		model, err := anthropic.NewAnthropic(opts...)
		if err != nil {
			return nil, err
		}
		return eval.WithoutSampling(model), nil
	case "openai":
		key := os.Getenv("OPENAI_API_KEY")
		if key == "" {
			return nil, fmt.Errorf("setup.%s: the openai provider reads its key from OPENAI_API_KEY, which is empty", name)
		}
		return openai.NewOpenAIChat(append(opts, models.WithAPIKey(key))...)
	default:
		return nil, fmt.Errorf(`setup.%s.provider is %q; the CLI supports "ollama", "anthropic" and "openai" (use the agno/eval package for other providers)`, name, m.Provider)
	}
}

// buildSuite builds only what the profile uses.
func buildSuite(cfg *eval.SuiteConfig, name string, p eval.Profile) (*eval.Suite, error) {
	s := &eval.Suite{Config: cfg, Profile: name}
	var err error
	if p.CheckGolden {
		if s.Chunks, err = chunkSource(cfg.Setup); err != nil {
			return nil, err
		}
	}
	if p.Retrieval != nil || p.Faithfulness != nil || p.Correctness != nil {
		if s.Retriever, err = retriever(cfg.Setup); err != nil {
			return nil, err
		}
	}
	if p.Faithfulness != nil || p.Correctness != nil {
		var gen *eval.GeneratorSetup
		var judge *eval.ModelSetup
		if cfg.Setup != nil {
			gen, judge = cfg.Setup.Generator, cfg.Setup.Judge
		}
		var gm *eval.ModelSetup
		var instructions string
		if gen != nil {
			gm, instructions = &gen.ModelSetup, gen.Instructions
		}
		model, err := buildModel("generator", gm)
		if err != nil {
			return nil, err
		}
		s.Generate = eval.ModelGenerator(model, instructions)
		if s.Judge, err = buildModel("judge", judge); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func writeJSON(path string, stdout io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeText(path, stdout, string(data)+"\n")
}

func writeText(path string, stdout io.Writer, text string) error {
	if path == "-" {
		_, err := io.WriteString(stdout, text)
		return err
	}
	if !strings.HasSuffix(text, "\n") {
		text += "\n"
	}
	return os.WriteFile(path, []byte(text), 0o644)
}
