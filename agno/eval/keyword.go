package eval

import (
	"context"
	"math"
	"sort"
	"strings"
	"unicode"

	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// KeywordRetriever searches chunks in memory with BM25, without a
// database. It gives the golden set a baseline to compare a vector store
// with, and lets examples and tests run anywhere.
func KeywordRetriever(chunks map[string]string) Retriever {
	k := &keywordIndex{docs: map[string]map[string]int{}, length: map[string]int{}, df: map[string]int{}, text: chunks}
	total := 0
	for id, text := range chunks {
		tf := map[string]int{}
		terms := tokenize(text)
		for _, t := range terms {
			tf[t]++
		}
		for t := range tf {
			k.df[t]++
		}
		k.docs[id] = tf
		k.length[id] = len(terms)
		total += len(terms)
		k.ids = append(k.ids, id)
	}
	sort.Strings(k.ids)
	if len(chunks) > 0 {
		k.avg = float64(total) / float64(len(chunks))
	}
	return k
}

type keywordIndex struct {
	ids    []string
	docs   map[string]map[string]int
	length map[string]int
	df     map[string]int
	text   map[string]string
	avg    float64
}

func (k *keywordIndex) Retrieve(ctx context.Context, query string, limit int) ([]Hit, error) {
	const k1, b = 1.2, 0.75
	n := float64(len(k.ids))
	terms := uniq(tokenize(query))
	var hits []Hit
	for _, id := range k.ids {
		score := 0.0
		for _, t := range terms {
			f := float64(k.docs[id][t])
			if f == 0 {
				continue
			}
			df := float64(k.df[t])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			score += idf * f * (k1 + 1) / (f + k1*(1-b+b*float64(k.length[id])/k.avg))
		}
		if score > 0 {
			hits = append(hits, Hit{ID: id, Score: score, Content: k.text[id]})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Score > hits[j].Score })
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, nil
}

// fold removes accents, so "configuração" matches "configuracao".
var fold = transform.Chain(norm.NFD, runes.Remove(runes.In(unicode.Mn)), norm.NFC)

// tokenize lowercases, removes accents and splits on anything that is not a
// letter or digit. There is no stemming: "discount" does not match
// "discounts".
func tokenize(s string) []string {
	folded, _, err := transform.String(fold, strings.ToLower(s))
	if err != nil {
		folded = strings.ToLower(s)
	}
	return strings.FieldsFunc(folded, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

func uniq(s []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, x := range s {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}
