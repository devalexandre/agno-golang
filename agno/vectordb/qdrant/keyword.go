package qdrant

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"unicode"

	"github.com/devalexandre/agno-golang/agno/vectordb"
	"github.com/qdrant/go-client/qdrant"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// contentField is the payload key holding a chunk's text.
const contentField = "content"

// DefaultKeywordCandidates caps how many points KeywordSearch reads back from
// Qdrant before ranking them with BM25.
const DefaultKeywordCandidates = 1000

// BM25 parameters.
const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// keywordStopwords are dropped from keyword queries: a whole question such as
// "how do I configure the retry?" is searched by its content words only.
var keywordStopwords = func() map[string]bool {
	words := strings.Fields(`
		a an and are as at be but by can do does for from has have how i if in into is it its
		me my not of on or our should so than that the their them then there these they this to
		was we what when where which who why will with would you your
		o os as um uma uns umas de do da dos das em no na nos nas por para pelo pela com sem
		e ou que qual quais quando onde como se ser sao eu meu minha voce nao ao aos`)
	m := make(map[string]bool, len(words))
	for _, w := range words {
		m[w] = true
	}
	return m
}()

// foldAccents removes diacritics ("configuração" -> "configuracao"), as the
// index's ASCII folding does.
func foldAccents(s string) string {
	t := transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)
	out, _, err := transform.String(t, s)
	if err != nil {
		return s
	}
	return out
}

// tokenizeText splits text into lowercase, accent-folded word tokens, the way
// the content index tokenizes: runs of letters and digits.
func tokenizeText(text string) []string {
	return strings.FieldsFunc(foldAccents(strings.ToLower(text)), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// keywordTerms returns the distinct search terms of a query, in order,
// without stopwords and one-character tokens.
func keywordTerms(query string) []string {
	seen := map[string]bool{}
	var terms []string
	for _, tok := range tokenizeText(query) {
		if len([]rune(tok)) < 2 || keywordStopwords[tok] || seen[tok] {
			continue
		}
		seen[tok] = true
		terms = append(terms, tok)
	}
	return terms
}

// bm25Scores scores each document's content against terms. docFreq holds the
// number of points in the collection containing each term and total the
// collection size; average length is taken over the given documents.
func bm25Scores(contents []string, terms []string, docFreq map[string]uint64, total uint64) []float64 {
	scores := make([]float64, len(contents))
	if len(contents) == 0 || len(terms) == 0 {
		return scores
	}
	tfs := make([]map[string]int, len(contents))
	lengths := make([]int, len(contents))
	sumLen := 0
	for i, c := range contents {
		toks := tokenizeText(c)
		lengths[i] = len(toks)
		sumLen += len(toks)
		tf := map[string]int{}
		for _, t := range toks {
			tf[t]++
		}
		tfs[i] = tf
	}
	avgLen := float64(sumLen) / float64(len(contents))
	if avgLen == 0 {
		avgLen = 1
	}
	n := float64(total)
	for _, term := range terms {
		df := float64(docFreq[term])
		if df == 0 {
			continue
		}
		if n < df {
			n = df
		}
		idf := math.Log(1 + (n-df+0.5)/(df+0.5))
		for i := range contents {
			f := float64(tfs[i][term])
			if f == 0 {
				continue
			}
			norm := 1 - bm25B + bm25B*float64(lengths[i])/avgLen
			scores[i] += idf * f * (bm25K1 + 1) / (f + bm25K1*norm)
		}
	}
	return scores
}

// rrfConstant is the k of Reciprocal Rank Fusion.
const rrfConstant = 60

// fuseRRF merges ranked lists with weighted Reciprocal Rank Fusion: a result
// scores weight/(k+rank) in each list it appears in. Ties keep first-seen
// order. Scores are rescaled so the best result scores 1.
func fuseRRF(limit int, lists [][]*vectordb.SearchResult, weights []float64) []*vectordb.SearchResult {
	type entry struct {
		res   *vectordb.SearchResult
		score float64
		order int
	}
	byID := map[string]*entry{}
	var entries []*entry
	for li, list := range lists {
		w := 1.0
		if li < len(weights) {
			w = weights[li]
		}
		for rank, r := range list {
			if r == nil || r.Document == nil {
				continue
			}
			id := r.Document.ID
			e, ok := byID[id]
			if !ok {
				e = &entry{res: r, order: len(entries)}
				byID[id] = e
				entries = append(entries, e)
			}
			e.score += w / float64(rrfConstant+rank+1)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].score != entries[j].score {
			return entries[i].score > entries[j].score
		}
		return entries[i].order < entries[j].order
	})
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	out := make([]*vectordb.SearchResult, len(entries))
	top := 0.0
	if len(entries) > 0 {
		top = entries[0].score
	}
	for i, e := range entries {
		score := 0.0
		if top > 0 {
			score = e.score / top
		}
		out[i] = &vectordb.SearchResult{Document: e.res.Document, Score: score, Distance: 1 - score}
	}
	return out
}

// ensureTextIndex creates the full-text index on the content field, once per
// Qdrant value. Without it Match_Text is a substring match on the whole
// value, so keyword search would only find chunks containing the query
// verbatim. Creating an index that exists is a no-op in Qdrant.
func (q *Qdrant) ensureTextIndex(ctx context.Context) error {
	q.textIndexMu.Lock()
	defer q.textIndexMu.Unlock()
	if q.textIndexReady {
		return nil
	}
	wait := true
	lowercase, fold := true, true
	minLen, maxLen := uint64(2), uint64(40)
	_, err := q.client.CreateFieldIndex(ctx, &qdrant.CreateFieldIndexCollection{
		CollectionName: q.collection,
		Wait:           &wait,
		FieldName:      contentField,
		FieldType:      qdrant.FieldType_FieldTypeText.Enum(),
		FieldIndexParams: qdrant.NewPayloadIndexParamsText(&qdrant.TextIndexParams{
			Tokenizer:    qdrant.TokenizerType_Word,
			Lowercase:    &lowercase,
			AsciiFolding: &fold,
			MinTokenLen:  &minLen,
			MaxTokenLen:  &maxLen,
		}),
	})
	if err != nil {
		return fmt.Errorf("failed to create full-text index on %q: %w", contentField, err)
	}
	q.textIndexReady = true
	return nil
}

// termCondition matches points whose content contains term.
func termCondition(term string) *qdrant.Condition {
	return qdrant.NewMatchText(contentField, term)
}

// withFilters returns a filter holding the caller's filters plus extra.
func withFilters(filters map[string]interface{}, must []*qdrant.Condition, should []*qdrant.Condition) *qdrant.Filter {
	f := &qdrant.Filter{}
	if len(filters) > 0 {
		if base := createQdrantFilter(filters); base != nil {
			f.Must = append(f.Must, base.Must...)
		}
	}
	f.Must = append(f.Must, must...)
	f.Should = should
	if len(f.Must) == 0 && len(f.Should) == 0 {
		return nil
	}
	return f
}

// count returns the exact number of points matching filter.
func (q *Qdrant) count(ctx context.Context, filter *qdrant.Filter) (uint64, error) {
	exact := true
	return q.client.Count(ctx, &qdrant.CountPoints{
		CollectionName: q.collection,
		Filter:         filter,
		Exact:          &exact,
	})
}

// KeywordSearch ranks chunks by BM25 over the query's content words.
//
// The query is split into terms (stopwords dropped). Qdrant's full-text index
// gives each term's document frequency and the candidate points, those
// containing at least one term; terms found in more than half of the
// collection are not used to pick candidates when rarer terms exist, so a
// common word does not flood the candidate set. Candidates (at most
// KeywordCandidates) are then scored with BM25 and the best limit returned.
func (q *Qdrant) KeywordSearch(ctx context.Context, query string, limit int, filters map[string]interface{}) ([]*vectordb.SearchResult, error) {
	terms := keywordTerms(query)
	if len(terms) == 0 || limit <= 0 {
		return nil, nil
	}
	if err := q.ensureTextIndex(ctx); err != nil {
		return nil, err
	}

	total, err := q.count(ctx, withFilters(filters, nil, nil))
	if err != nil {
		return nil, fmt.Errorf("failed to count points: %w", err)
	}
	if total == 0 {
		return nil, nil
	}

	docFreq := make(map[string]uint64, len(terms))
	var rare, common []*qdrant.Condition
	for _, term := range terms {
		df, err := q.count(ctx, withFilters(filters, []*qdrant.Condition{termCondition(term)}, nil))
		if err != nil {
			return nil, fmt.Errorf("failed to count term %q: %w", term, err)
		}
		docFreq[term] = df
		switch {
		case df == 0:
		case df*2 > total:
			common = append(common, termCondition(term))
		default:
			rare = append(rare, termCondition(term))
		}
	}
	should := rare
	if len(should) == 0 {
		should = common
	}
	if len(should) == 0 {
		return nil, nil
	}

	candidates, err := q.scrollCandidates(ctx, withFilters(filters, nil, should), q.keywordCandidates)
	if err != nil {
		return nil, err
	}

	contents := make([]string, len(candidates))
	for i, c := range candidates {
		contents[i] = c.Document.Content
	}
	scores := bm25Scores(contents, terms, docFreq, total)
	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return scores[order[a]] > scores[order[b]] })

	var results []*vectordb.SearchResult
	top := 0.0
	for _, i := range order {
		if scores[i] <= 0 || len(results) == limit {
			break
		}
		if top == 0 {
			top = scores[i]
		}
		r := candidates[i]
		r.Score = scores[i]
		r.Distance = 1 - scores[i]/top
		results = append(results, r)
	}
	return results, nil
}

// scrollCandidates reads up to max points matching filter, with payloads.
func (q *Qdrant) scrollCandidates(ctx context.Context, filter *qdrant.Filter, max int) ([]*vectordb.SearchResult, error) {
	if max <= 0 {
		max = DefaultKeywordCandidates
	}
	var out []*vectordb.SearchResult
	var offset *qdrant.PointId
	for len(out) < max {
		page := uint32(min(256, max-len(out)))
		points, next, err := q.client.ScrollAndOffset(ctx, &qdrant.ScrollPoints{
			CollectionName: q.collection,
			Filter:         filter,
			Limit:          &page,
			Offset:         offset,
			WithPayload:    qdrant.NewWithPayload(true),
		})
		if err != nil {
			return nil, fmt.Errorf("failed to scroll points: %w", err)
		}
		for _, p := range points {
			doc, err := q.payloadToDocument(p.Payload)
			if err != nil {
				continue
			}
			if doc.ID == "" {
				doc.ID = pointIDToString(p.Id)
			}
			out = append(out, &vectordb.SearchResult{Document: doc})
		}
		if next == nil || len(points) == 0 {
			break
		}
		offset = next
	}
	return out, nil
}
