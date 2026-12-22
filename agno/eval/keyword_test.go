package eval

import (
	"context"
	"testing"
)

func TestKeywordRetriever(t *testing.T) {
	r := KeywordRetriever(map[string]string{
		"a": "Run make deploy to publish the service to Cloud Run.",
		"b": "Discounts are capped at 10% per order.",
		"c": "The deploy pipeline runs tests first. Deploy deploy.",
	})
	hits, err := r.Retrieve(context.Background(), "How do I deploy?", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) != 2 || hits[0].ID != "c" || hits[1].ID != "a" {
		t.Fatalf("hits = %+v", hits)
	}
	if hits[0].Content == "" {
		t.Error("no content")
	}
	if hits, _ := r.Retrieve(context.Background(), "are discounts capped?", 1); len(hits) != 1 || hits[0].ID != "b" {
		t.Errorf("limit or ranking: %+v", hits)
	}
	if hits, _ := KeywordRetriever(nil).Retrieve(context.Background(), "x", 3); len(hits) != 0 {
		t.Errorf("empty index = %+v", hits)
	}
}
