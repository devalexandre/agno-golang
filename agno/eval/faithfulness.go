package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/devalexandre/agno-golang/agno/models"
)

// Generator answers a query from the chunks the search returned. In a RAG
// app it is the agent with its context built from hits. FaithfulnessEval
// does the search itself and hands the same hits to the generator and to the
// judge, so the judge sees exactly what the model saw.
type Generator func(ctx context.Context, query string, hits []Hit) (string, error)

// faithfulnessPrompt asks the judge to split the answer into claims and
// check each against the chunks.
const faithfulnessPrompt = `You check whether an answer is supported by the context it was written from.

## Inputs
- question: what the user asked.
- chunks: the only context the answer may rely on, each with an id.
- answer: the text to check.

## Instructions
1. Split the answer into short, atomic factual claims. Leave out greetings, hedges and statements that the information was not found.
2. For each claim, decide whether the chunks support it. A claim is supported only when a chunk states it or directly implies it. General knowledge does not count.
3. For a supported claim, give the id of the chunk that supports it, exactly as written in the chunk tag. A supported claim without a chunk id counts as unsupported. For an unsupported claim, give an empty chunk.
4. If the answer only says the information is not in the context, return an empty list of claims.

## Output Format
Respond with a single JSON object and nothing else:
{"claims": [{"text": "<claim>", "supported": true, "chunk": "<chunk id>"}, {"text": "<claim>", "supported": false, "chunk": ""}]}
`

// Claim is one statement of an answer, as the judge split it.
type Claim struct {
	Text      string `json:"text"`
	Supported bool   `json:"supported"`
	// Chunk is the ID of the supporting chunk.
	Chunk string `json:"chunk"`
	// UnknownChunk is set when the judge cited a chunk that was not in the
	// context. Such a claim counts as unsupported.
	UnknownChunk bool `json:"unknown_chunk,omitempty"`
	// NoChunk is set when the judge marked the claim supported but cited no
	// chunk. Small judges do this often, right where the answer invents
	// things, so such a claim counts as unsupported.
	NoChunk bool `json:"no_chunk,omitempty"`
}

// counts reports whether the claim counts as supported: the judge said so
// and cited a chunk that was in the context.
func (cl Claim) counts() bool { return cl.Supported && !cl.UnknownChunk && !cl.NoChunk }

// FaithfulnessCase is the result of one golden case.
type FaithfulnessCase struct {
	ID        string   `json:"id"`
	Query     string   `json:"query"`
	Retrieved []string `json:"retrieved"`
	Answer    string   `json:"answer"`
	Claims    []Claim  `json:"claims"`
	// Score is supported claims / claims; 1 when the answer makes no claim,
	// such as "the documents do not say".
	Score float64 `json:"score"`
	// Error is set when the search, the generator or the judge failed even
	// after a retry. The case is left out of the score.
	Error string `json:"error,omitempty"`
}

// Unsupported returns the claims that count as unsupported.
func (c FaithfulnessCase) Unsupported() []Claim {
	var out []Claim
	for _, cl := range c.Claims {
		if !cl.counts() {
			out = append(out, cl)
		}
	}
	return out
}

// FaithfulnessResult is the result of a FaithfulnessEval.
type FaithfulnessResult struct {
	Cases []FaithfulnessCase `json:"cases"`
	// Score is the mean of the case scores.
	Score float64 `json:"score"`
	// Claims and Supported count claims over every case.
	Claims    int `json:"claims"`
	Supported int `json:"supported"`
	// Failed are the IDs of the cases that failed.
	Failed []string `json:"failed,omitempty"`
}

// ComputeStats recomputes the totals from Cases.
func (r *FaithfulnessResult) ComputeStats() {
	r.Score, r.Claims, r.Supported = 0, 0, 0
	r.Failed = nil
	scored := 0
	for _, c := range r.Cases {
		if c.Error != "" {
			r.Failed = append(r.Failed, c.ID)
			continue
		}
		scored++
		r.Score += c.Score
		r.Claims += len(c.Claims)
		r.Supported += len(c.Claims) - len(c.Unsupported())
	}
	if scored > 0 {
		r.Score /= float64(scored)
	}
}

// PrintSummary writes the score and every unsupported claim: that is where
// hallucinations show up. It is colored when w is a terminal (see UseColor).
func (r *FaithfulnessResult) PrintSummary(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	r.printSummary(w, textStyle{color: UseColor(w)})
}

func (r *FaithfulnessResult) printSummary(w io.Writer, st textStyle) {
	fmt.Fprintf(w, "%s %d cases, score %.3f (%d of %d claims supported)\n", st.bold("Faithfulness:"), len(r.Cases)-len(r.Failed), r.Score, r.Supported, r.Claims)
	fmt.Fprintf(w, "  %-10s %.3f  %s\n", "score", r.Score, st.bar(r.Score))
	for _, c := range r.Cases {
		if c.Error != "" {
			fmt.Fprintf(w, "  %s: failed, left out of the score: %s\n", st.red(c.ID), c.Error)
			continue
		}
		bad := c.Unsupported()
		if len(bad) == 0 {
			continue
		}
		fmt.Fprintf(w, "  %s: %q\n", st.bold(c.ID), c.Query)
		for _, cl := range bad {
			note := ""
			switch {
			case cl.UnknownChunk:
				note = fmt.Sprintf(" (the judge cited %s, which was not in the context)", cl.Chunk)
			case cl.NoChunk:
				note = " (the judge called it supported but cited no chunk)"
			}
			fmt.Fprintf(w, "    %s %s%s\n", st.red("unsupported:"), cl.Text, st.dim(note))
		}
	}
}

// FaithfulnessEval checks that answers only state what the retrieved chunks
// say. It searches each golden case, asks Generate for an answer from those
// hits, and has Judge split the answer into claims and check each one.
//
// Use temperature 0 and a judge model larger than the one being evaluated,
// and check about 20 of its decisions by hand before trusting the score.
type FaithfulnessEval struct {
	Name      string
	Retriever Retriever
	Generate  Generator
	Judge     Judge
	Golden    *GoldenSet
	K         int
	Tags      []string
	// MaxErrorRate is the share of cases that may still fail after one
	// retry; they are kept with Error set and left out of the score. Above
	// it, Run returns an error. 0 stops at the first failure.
	MaxErrorRate float64
	// FilePathToSaveResults, when set, receives the result as JSON.
	FilePathToSaveResults string
	PrintSummary          bool
	Writer                io.Writer

	Result *FaithfulnessResult
}

// Run searches, generates and judges every selected case.
func (e *FaithfulnessEval) Run(ctx context.Context) (*FaithfulnessResult, error) {
	switch {
	case e.Retriever == nil:
		return nil, errors.New("eval: FaithfulnessEval needs a Retriever")
	case e.Generate == nil:
		return nil, errors.New("eval: FaithfulnessEval needs a Generate function")
	case e.Judge == nil:
		return nil, errors.New("eval: FaithfulnessEval needs a Judge")
	case e.Golden == nil:
		return nil, errors.New("eval: FaithfulnessEval needs a Golden set")
	}
	cases := e.Golden.Filter(e.Tags...)
	if len(cases) == 0 {
		return nil, fmt.Errorf("eval: no golden case has the tags %v", e.Tags)
	}
	k := e.Golden.k(e.K)
	result := &FaithfulnessResult{}
	budget := &errorBudget{eval: "faithfulness", rate: e.MaxErrorRate, total: len(cases)}
	for _, c := range cases {
		var fc FaithfulnessCase
		err := retryOnce(ctx, func() error {
			hits, answer, err := generateAnswer(ctx, e.Retriever, e.Generate, c, k)
			if err != nil {
				return err
			}
			fc, err = JudgeFaithfulness(ctx, e.Judge, c, hits, answer)
			return err
		})
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err := budget.fail(err); err != nil {
				return nil, err
			}
			fc = FaithfulnessCase{ID: c.ID, Query: c.Query, Error: err.Error()}
		}
		result.Cases = append(result.Cases, fc)
	}
	result.ComputeStats()
	e.Result = result
	if err := storeResultInFile(e.FilePathToSaveResults, e.Name, "", TypeFaithfulness, result); err != nil {
		return nil, err
	}
	if e.PrintSummary {
		result.PrintSummary(e.Writer)
	}
	return result, nil
}

// generateAnswer searches a case and asks the generator for an answer.
func generateAnswer(ctx context.Context, r Retriever, gen Generator, c GoldenCase, k int) ([]Hit, string, error) {
	hits, err := r.Retrieve(ctx, c.Query, k)
	if err != nil {
		return nil, "", fmt.Errorf("eval: search for case %q failed: %w", c.ID, err)
	}
	answer, err := gen(ctx, c.Query, hits)
	if err != nil {
		return nil, "", fmt.Errorf("eval: generating the answer for case %q failed: %w", c.ID, err)
	}
	if strings.TrimSpace(answer) == "" {
		return nil, "", fmt.Errorf("eval: the generator returned an empty answer for case %q", c.ID)
	}
	return hits, answer, nil
}

// JudgeFaithfulness has the judge check one answer against the hits it was
// written from.
func JudgeFaithfulness(ctx context.Context, judge Judge, c GoldenCase, hits []Hit, answer string) (FaithfulnessCase, error) {
	var input strings.Builder
	fmt.Fprintf(&input, "<question>\n%s\n</question>\n\n<chunks>\n", c.Query)
	ids := make([]string, len(hits))
	known := make(map[string]bool, len(hits))
	for i, h := range hits {
		ids[i] = h.ID
		known[h.ID] = true
		fmt.Fprintf(&input, "<chunk id=%q>\n%s\n</chunk>\n", h.ID, h.Content)
	}
	if len(hits) == 0 {
		input.WriteString("(the search returned nothing)\n")
	}
	fmt.Fprintf(&input, "</chunks>\n\n<answer>\n%s\n</answer>", answer)

	resp, err := judge.Invoke(ctx, []models.Message{
		{Role: models.TypeSystemRole, Content: faithfulnessPrompt},
		{Role: models.TypeUserRole, Content: input.String()},
	}, models.WithTemperature(0))
	if err != nil {
		return FaithfulnessCase{}, fmt.Errorf("eval: the judge failed on case %q: %w", c.ID, err)
	}
	if resp == nil || strings.TrimSpace(resp.Content) == "" {
		return FaithfulnessCase{}, fmt.Errorf("eval: the judge returned an empty response on case %q", c.ID)
	}
	claims, err := parseClaims(resp.Content)
	if err != nil {
		return FaithfulnessCase{}, fmt.Errorf("eval: case %q: %w", c.ID, err)
	}
	supported := 0
	for i := range claims {
		cl := &claims[i]
		cl.Chunk = strings.TrimSpace(cl.Chunk)
		if cl.Supported {
			cl.NoChunk = cl.Chunk == ""
			cl.UnknownChunk = cl.Chunk != "" && !known[cl.Chunk]
		}
		if cl.counts() {
			supported++
		}
	}
	score := 1.0
	if len(claims) > 0 {
		score = float64(supported) / float64(len(claims))
	}
	return FaithfulnessCase{ID: c.ID, Query: c.Query, Retrieved: ids, Answer: answer, Claims: claims, Score: score}, nil
}

// parseClaims reads the judge's JSON answer.
func parseClaims(content string) ([]Claim, error) {
	raw := extractJSONObject(content)
	if raw == "" {
		return nil, fmt.Errorf("the judge did not answer with JSON: %q", truncate(content, 200))
	}
	var parsed struct {
		Claims *[]Claim `json:"claims"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("the judge's JSON is invalid: %w", err)
	}
	if parsed.Claims == nil {
		return nil, fmt.Errorf("the judge's JSON has no claims list: %q", truncate(raw, 200))
	}
	for i, cl := range *parsed.Claims {
		if strings.TrimSpace(cl.Text) == "" {
			return nil, fmt.Errorf("claim %d from the judge has no text", i+1)
		}
	}
	return *parsed.Claims, nil
}

// truncate keeps the first n runes, so a multi-byte letter is never cut.
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// DefaultGeneratorInstructions is the system prompt of ModelGenerator.
const DefaultGeneratorInstructions = `Answer the question using only the context below.
If the context does not contain the answer, say you do not know. Be concise.`

// ModelGenerator answers from the retrieved chunks with a model, the way a
// simple RAG agent would. Any agno model fits, since every model satisfies
// Judge. Empty instructions mean DefaultGeneratorInstructions.
func ModelGenerator(model Judge, instructions string) Generator {
	if instructions == "" {
		instructions = DefaultGeneratorInstructions
	}
	return func(ctx context.Context, query string, hits []Hit) (string, error) {
		var b strings.Builder
		for _, h := range hits {
			fmt.Fprintf(&b, "[%s]\n%s\n\n", h.ID, h.Content)
		}
		resp, err := model.Invoke(ctx, []models.Message{
			{Role: models.TypeSystemRole, Content: instructions + "\n\nContext:\n\n" + b.String()},
			{Role: models.TypeUserRole, Content: query},
		})
		if err != nil {
			return "", err
		}
		if resp == nil {
			return "", errors.New("the model returned no response")
		}
		return resp.Content, nil
	}
}
