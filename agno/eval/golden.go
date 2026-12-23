package eval

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultK is the cutoff used when neither the evaluation nor the golden set
// sets one.
const DefaultK = 5

// GoldenSet is the answer key of a RAG evaluation: questions, the chunks that
// answer them and, optionally, the expected answers. It lives in a YAML file
// versioned with the documents it describes:
//
//	name: project-docs
//	k: 4
//	cases:
//	  - id: deploy-cloud-run
//	    query: "how do I deploy the service?"
//	    relevant:
//	      - id: "deploy/cloud-run.md#2"
//	        grade: 3
//	    expected_answer: "With make deploy, which publishes to Cloud Run."
//	    tags: [smoke]
type GoldenSet struct {
	Name  string       `yaml:"name" json:"name"`
	K     int          `yaml:"k,omitempty" json:"k,omitempty"`
	Cases []GoldenCase `yaml:"cases" json:"cases"`

	// Path is the file the set was loaded from, if any.
	Path string `yaml:"-" json:"-"`
}

// GoldenCase is one question of the golden set.
type GoldenCase struct {
	// ID is unique and never changes: results and baselines are compared by it.
	ID    string `yaml:"id" json:"id"`
	Query string `yaml:"query" json:"query"`
	// Relevant are the chunks that answer the query.
	Relevant []GoldenRelevant `yaml:"relevant" json:"relevant"`
	// ExpectedAnswer is optional. Without it the case is left out of the
	// correctness evaluation.
	ExpectedAnswer string   `yaml:"expected_answer,omitempty" json:"expected_answer,omitempty"`
	Tags           []string `yaml:"tags,omitempty" json:"tags,omitempty"`
}

// GoldenRelevant is a chunk that answers a golden case.
type GoldenRelevant struct {
	// ID is the Document.ID the indexer stores for the chunk.
	ID string `yaml:"id" json:"id"`
	// Grade is how much the chunk answers the query: 3 answers it fully,
	// 2 mostly, 1 helps, 0 irrelevant. It is optional and defaults to 1; only NDCG uses values
	// other than 1. Allowed range: 0 to MaxGrade.
	Grade *float64 `yaml:"grade,omitempty" json:"grade,omitempty"`
}

// MaxGrade is the highest grade a relevant chunk can have.
const MaxGrade = 3

// GradeValue returns the grade, 1 when it is not set.
func (r GoldenRelevant) GradeValue() float64 {
	if r.Grade == nil {
		return 1
	}
	return *r.Grade
}

// Grades returns the case's relevant IDs with their grades, as the metric
// functions take them.
func (c GoldenCase) Grades() map[string]float64 {
	m := make(map[string]float64, len(c.Relevant))
	for _, r := range c.Relevant {
		m[r.ID] = r.GradeValue()
	}
	return m
}

// HasTag reports whether the case has any of tags. With no tags it is true.
func (c GoldenCase) HasTag(tags ...string) bool {
	if len(tags) == 0 {
		return true
	}
	for _, want := range tags {
		for _, t := range c.Tags {
			if t == want {
				return true
			}
		}
	}
	return false
}

// LoadGoldenSet reads and validates a golden set file.
func LoadGoldenSet(path string) (*GoldenSet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("eval: read golden set: %w", err)
	}
	g, err := ParseGoldenSet(data)
	if err != nil {
		return nil, fmt.Errorf("eval: golden set %s: %w", path, err)
	}
	g.Path = path
	return g, nil
}

// ParseGoldenSet reads and validates a golden set from YAML. Unknown fields
// are errors, so a typo such as "relevent" does not silently drop data.
func ParseGoldenSet(data []byte) (*GoldenSet, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var g GoldenSet
	if err := dec.Decode(&g); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	if err := g.Validate(); err != nil {
		return nil, err
	}
	return &g, nil
}

// Validate checks the rules of the format: unique case IDs, a query and at
// least one relevant chunk per case, unique relevant IDs, grades between 0
// and MaxGrade and a non-negative k. It reports every problem at once.
func (g *GoldenSet) Validate() error {
	var errs []error
	if g.K < 0 {
		errs = append(errs, fmt.Errorf("k must not be negative, got %d", g.K))
	}
	if len(g.Cases) == 0 {
		errs = append(errs, errors.New("no cases"))
	}
	seen := map[string]bool{}
	for i, c := range g.Cases {
		where := fmt.Sprintf("case %d", i+1)
		if c.ID != "" {
			where = fmt.Sprintf("case %q", c.ID)
		}
		switch {
		case strings.TrimSpace(c.ID) == "":
			errs = append(errs, fmt.Errorf("%s: id is required", where))
		case seen[c.ID]:
			errs = append(errs, fmt.Errorf("%s: id is used by another case", where))
		}
		seen[c.ID] = true
		if strings.TrimSpace(c.Query) == "" {
			errs = append(errs, fmt.Errorf("%s: query is required", where))
		}
		if len(c.Relevant) == 0 {
			errs = append(errs, fmt.Errorf("%s: relevant needs at least one chunk", where))
		}
		ids := map[string]bool{}
		positive := false
		for _, r := range c.Relevant {
			if strings.TrimSpace(r.ID) == "" {
				errs = append(errs, fmt.Errorf("%s: a relevant chunk has no id", where))
				continue
			}
			if ids[r.ID] {
				errs = append(errs, fmt.Errorf("%s: relevant chunk %q is listed twice", where, r.ID))
			}
			ids[r.ID] = true
			if g := r.GradeValue(); g < 0 || g > MaxGrade {
				errs = append(errs, fmt.Errorf("%s: relevant chunk %q has grade %v, want 0 to %d", where, r.ID, g, MaxGrade))
			} else if g > 0 {
				positive = true
			}
		}
		if len(c.Relevant) > 0 && !positive {
			errs = append(errs, fmt.Errorf("%s: every relevant chunk has grade 0, so the case can never pass", where))
		}
	}
	return errors.Join(errs...)
}

// Filter returns the cases with any of tags, or all cases when tags is empty.
func (g *GoldenSet) Filter(tags ...string) []GoldenCase {
	var out []GoldenCase
	for _, c := range g.Cases {
		if c.HasTag(tags...) {
			out = append(out, c)
		}
	}
	return out
}

// RelevantIDs returns every distinct relevant chunk ID of the set, in the
// order they first appear.
func (g *GoldenSet) RelevantIDs() []string {
	seen := map[string]bool{}
	var out []string
	for _, c := range g.Cases {
		for _, r := range c.Relevant {
			if !seen[r.ID] {
				seen[r.ID] = true
				out = append(out, r.ID)
			}
		}
	}
	return out
}

// k returns the cutoff: the given one, else the set's, else DefaultK.
func (g *GoldenSet) k(override int) int {
	switch {
	case override > 0:
		return override
	case g != nil && g.K > 0:
		return g.K
	}
	return DefaultK
}
