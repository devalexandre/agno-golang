package qdrant

import (
	"reflect"
	"testing"

	"github.com/devalexandre/agno-golang/agno/document"
	"github.com/devalexandre/agno-golang/agno/vectordb"
)

func TestKeywordTerms(t *testing.T) {
	got := keywordTerms("How do I configure the RETRY for a tool? Como configurar o retry?")
	want := []string{"configure", "retry", "tool", "configurar"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("keywordTerms = %v, want %v", got, want)
	}
	if terms := keywordTerms("how do I?"); len(terms) != 0 {
		t.Fatalf("stopwords only: got %v", terms)
	}
}

func TestTokenizeTextFoldsAccents(t *testing.T) {
	got := tokenizeText("Configuração de Sessão: v2!")
	want := []string{"configuracao", "de", "sessao", "v2"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tokenizeText = %v, want %v", got, want)
	}
}

func TestBM25PrefersRareTermsAndDensity(t *testing.T) {
	contents := []string{
		"agent agent agent agent",                // only the common term
		"agent retry policy for the tool",        // rare term once
		"retry retry: set the retry count",       // rare term three times
		"something unrelated about memory store", // nothing
	}
	docFreq := map[string]uint64{"agent": 900, "retry": 10}
	s := bm25Scores(contents, []string{"agent", "retry"}, docFreq, 1000)
	if !(s[2] > s[1] && s[1] > s[0] && s[0] > s[3]) {
		t.Fatalf("unexpected order: %v", s)
	}
	if s[3] != 0 {
		t.Fatalf("doc without terms scored %v", s[3])
	}
}

func TestBM25UnknownTermIgnored(t *testing.T) {
	s := bm25Scores([]string{"retry"}, []string{"retry", "missing"}, map[string]uint64{"retry": 1}, 10)
	if s[0] <= 0 {
		t.Fatalf("score = %v", s[0])
	}
}

func res(id string) *vectordb.SearchResult {
	return &vectordb.SearchResult{Document: &document.Document{ID: id}}
}

func ids(rs []*vectordb.SearchResult) []string {
	out := make([]string, len(rs))
	for i, r := range rs {
		out[i] = r.Document.ID
	}
	return out
}

func TestFuseRRF(t *testing.T) {
	vector := []*vectordb.SearchResult{res("a"), res("b"), res("c")}
	keyword := []*vectordb.SearchResult{res("c"), res("d"), res("b")}

	got := fuseRRF(3, [][]*vectordb.SearchResult{vector, keyword}, []float64{0.5, 0.5})
	// b: ranks 2+3, c: ranks 3+1, a: rank 1 only.
	if want := []string{"c", "b", "a"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("fused = %v, want %v", ids(got), want)
	}
	if got[0].Score != 1 {
		t.Fatalf("top score = %v, want 1", got[0].Score)
	}

	// Weight 0 on keyword keeps the vector order.
	got = fuseRRF(3, [][]*vectordb.SearchResult{vector, keyword}, []float64{1, 0})
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("vector only = %v, want %v", ids(got), want)
	}

	// Found by both lists beats first place in one, even when that list
	// weighs much more: b (vector #2, keyword #3) passes a (vector #1).
	got = fuseRRF(1, [][]*vectordb.SearchResult{vector, keyword}, []float64{0.95, 0.05})
	if want := []string{"b"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("weighted = %v, want %v", ids(got), want)
	}
}

func TestFuseRRFKeywordOnly(t *testing.T) {
	got := fuseRRF(5, [][]*vectordb.SearchResult{nil, {res("x"), res("y")}}, []float64{0.7, 0.3})
	if want := []string{"x", "y"}; !reflect.DeepEqual(ids(got), want) {
		t.Fatalf("fused = %v, want %v", ids(got), want)
	}
}
