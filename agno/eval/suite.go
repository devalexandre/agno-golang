package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Exit codes of a suite run, for CI.
const (
	// ExitPassed means every gate passed.
	ExitPassed = 0
	// ExitFailed means a metric is under its min or dropped more than its
	// max_drop from the baseline.
	ExitFailed = 1
	// ExitError means the run could not finish: invalid YAML, the database
	// is down, the judge did not answer.
	ExitError = 2
	// ExitNeedsReview means the golden set needs a person: cited chunks
	// changed, moved, disappeared or are not locked. It wins over
	// ExitFailed, because metrics on a stale golden set are not reliable.
	ExitNeedsReview = 3
)

// SuiteConfig is a suite file:
//
//	golden: evals/golden.yaml
//	baseline: evals/baseline.json
//	profiles:
//	  pr:
//	    tags: [smoke]
//	    check_golden: true
//	    retrieval:
//	      k: 4
//	      min:      { hit: 0.90, mrr: 0.70 }
//	      max_drop: { hit: 0.02, mrr: 0.03 }
//
// Paths are relative to the working directory, usually the repository root.
type SuiteConfig struct {
	Golden   string             `yaml:"golden"`
	Baseline string             `yaml:"baseline,omitempty"`
	Profiles map[string]Profile `yaml:"profiles"`
	// Setup says how the agno-eval CLI builds the chunk source, retriever,
	// generator and judge. Programs that build a Suite themselves ignore it.
	Setup *SuiteSetup `yaml:"setup,omitempty"`

	Path string `yaml:"-"`
}

// SuiteSetup configures the components the agno-eval CLI builds.
//
//	setup:
//	  docs: docs/
//	  chunk_ids: agno            # "path#n" (default) or "agno": path_chunk_n
//	  chunker: { strategy: MarkdownChunker, size: 1500, overlap: 0 }
//	  retriever: { type: qdrant, host: localhost, port: 6334, collection: docs, search: hybrid }
//	  embedder:  { provider: ollama, model: nomic-embed-text, dimensions: 768 }
//	  generator: { provider: ollama, model: llama3.1:8b }
//	  judge:     { provider: ollama, model: qwen2.5:14b }
type SuiteSetup struct {
	// Docs is the directory the golden set's chunks come from.
	Docs string `yaml:"docs,omitempty"`
	// Extensions overrides the file extensions read from Docs.
	Extensions []string `yaml:"extensions,omitempty"`
	// ChunkIDs is "path#n" (default) or "agno".
	ChunkIDs  string          `yaml:"chunk_ids,omitempty"`
	Chunker   *ChunkerSetup   `yaml:"chunker,omitempty"`
	Retriever *RetrieverSetup `yaml:"retriever,omitempty"`
	Embedder  *ModelSetup     `yaml:"embedder,omitempty"`
	Generator *GeneratorSetup `yaml:"generator,omitempty"`
	Judge     *ModelSetup     `yaml:"judge,omitempty"`
}

// ChunkerSetup names an agno chunking strategy. With no chunker, files are
// split on blank lines.
type ChunkerSetup struct {
	Strategy string `yaml:"strategy"`
	Size     int    `yaml:"size,omitempty"`
	Overlap  int    `yaml:"overlap,omitempty"`
}

// RetrieverSetup picks the retriever: "keyword" searches the chunks of
// Docs in memory, with no database; "qdrant" searches a collection.
type RetrieverSetup struct {
	Type       string `yaml:"type"`
	Host       string `yaml:"host,omitempty"`
	Port       int    `yaml:"port,omitempty"`
	Collection string `yaml:"collection,omitempty"`
	// Search is vector, keyword or hybrid.
	Search string `yaml:"search,omitempty"`
}

// ModelSetup picks a model or embedder. Provider is "ollama" (Host
// defaults to http://localhost:11434) or, for the generator and the judge,
// "anthropic" (key from ANTHROPIC_API_KEY, model claude-opus-5-5 by
// default) or "openai" (key from OPENAI_API_KEY).
type ModelSetup struct {
	Provider   string `yaml:"provider"`
	Model      string `yaml:"model,omitempty"`
	Host       string `yaml:"host,omitempty"`
	Dimensions int    `yaml:"dimensions,omitempty"`
	// NumCtx sets Ollama's context window for the generator and the judge.
	// Ollama's default is small and it cuts longer prompts silently, so
	// the judge would score an answer without seeing every chunk. Set it
	// above the instructions plus k chunks plus the answer, such as 8192,
	// but no larger than needed: a bigger window takes more memory, and a
	// model that no longer fits in the GPU runs partly on the CPU.
	NumCtx int `yaml:"num_ctx,omitempty"`
}

// GeneratorSetup is the model that answers from the retrieved chunks.
type GeneratorSetup struct {
	ModelSetup `yaml:",inline"`
	// Instructions replace the default system prompt.
	Instructions string `yaml:"instructions,omitempty"`
}

// Profile is one set of evaluations and gates, such as "pr" or "nightly".
type Profile struct {
	// Tags keeps only the golden cases with any of these tags.
	Tags []string `yaml:"tags,omitempty"`
	// CheckGolden fails the run with ExitNeedsReview when the golden set
	// needs review.
	CheckGolden bool `yaml:"check_golden,omitempty"`
	// MaxErrorRate is the share of cases of each evaluation that may fail
	// after one retry, such as a judge timeout or broken JSON. Failed cases
	// are reported and left out of the metrics. Above it the run fails
	// with ExitError. Default DefaultSuiteMaxErrorRate.
	MaxErrorRate *float64       `yaml:"max_error_rate,omitempty"`
	Retrieval    *RetrievalGate `yaml:"retrieval,omitempty"`
	Faithfulness *Gate          `yaml:"faithfulness,omitempty"`
	Correctness  *Gate          `yaml:"correctness,omitempty"`
}

// Gate holds the limits of one evaluation, by metric name.
type Gate struct {
	// Min fails the run when a metric is under it.
	Min map[string]float64 `yaml:"min,omitempty" json:"min,omitempty"`
	// MaxDrop fails the run when a metric fell more than this from the
	// baseline, comparing only the cases both runs have.
	MaxDrop map[string]float64 `yaml:"max_drop,omitempty" json:"max_drop,omitempty"`
}

// RetrievalGate is the retrieval gate plus its cutoff.
type RetrievalGate struct {
	K    int `yaml:"k,omitempty"`
	Gate `yaml:",inline"`
}

// Metric names each gate accepts.
var gateMetrics = map[string][]string{
	"retrieval":    {"hit", "recall", "mrr", "ndcg"},
	"faithfulness": {"score"},
	"correctness":  {"avg_score"},
}

// LoadSuiteConfig reads and validates a suite file.
func LoadSuiteConfig(path string) (*SuiteConfig, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("eval: read suite: %w", err)
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	var c SuiteConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("eval: suite %s is not valid YAML: %w", path, err)
	}
	c.Path = path
	if err := c.Validate(); err != nil {
		return nil, fmt.Errorf("eval: suite %s: %w", path, err)
	}
	return &c, nil
}

// Validate checks the profiles and metric names.
func (c *SuiteConfig) Validate() error {
	var errs []error
	if c.Golden == "" {
		errs = append(errs, errors.New("golden is required"))
	}
	if len(c.Profiles) == 0 {
		errs = append(errs, errors.New("no profiles"))
	}
	for name, p := range c.Profiles {
		if p.MaxErrorRate != nil && (*p.MaxErrorRate < 0 || *p.MaxErrorRate > 1) {
			errs = append(errs, fmt.Errorf("profile %s: max_error_rate must be between 0 and 1", name))
		}
		if p.Retrieval == nil && p.Faithfulness == nil && p.Correctness == nil && !p.CheckGolden {
			errs = append(errs, fmt.Errorf("profile %s: nothing to run", name))
		}
		if p.Retrieval != nil {
			if p.Retrieval.K < 0 {
				errs = append(errs, fmt.Errorf("profile %s: retrieval k must not be negative", name))
			}
			errs = append(errs, checkGate(name, "retrieval", &p.Retrieval.Gate)...)
		}
		errs = append(errs, checkGate(name, "faithfulness", p.Faithfulness)...)
		errs = append(errs, checkGate(name, "correctness", p.Correctness)...)
	}
	return errors.Join(errs...)
}

func checkGate(profile, eval string, g *Gate) []error {
	if g == nil {
		return nil
	}
	var errs []error
	valid := gateMetrics[eval]
	for kind, m := range map[string]map[string]float64{"min": g.Min, "max_drop": g.MaxDrop} {
		for metric, v := range m {
			if !containsString(valid, metric) {
				errs = append(errs, fmt.Errorf("profile %s: %s %s: unknown metric %q, want one of %s", profile, eval, kind, metric, strings.Join(valid, ", ")))
			}
			if v < 0 {
				errs = append(errs, fmt.Errorf("profile %s: %s %s %s must not be negative", profile, eval, kind, metric))
			}
		}
	}
	return errs
}

// Suite runs one profile of a suite.
type Suite struct {
	Config  *SuiteConfig
	Profile string

	// Golden is loaded from Config.Golden when nil.
	Golden *GoldenSet
	// Retriever is required by the retrieval, faithfulness and correctness
	// evaluations.
	Retriever Retriever
	// Generate and Judge are required by faithfulness and correctness.
	Generate Generator
	Judge    Judge
	// Chunks is required when the profile checks the golden set. The lock
	// is read from LockPath(Config.Golden).
	Chunks ChunkSource
	// Baseline is loaded from Config.Baseline when nil and the file exists.
	Baseline *SuiteResult
	// Components names what produced the scores, such as
	// {"retriever": "qdrant:docs:hybrid", "judge": "anthropic:claude-opus-5-5"}.
	// They are saved in the result, and max_drop does not compare with a
	// baseline whose components differ: a new judge changes the scores
	// without the pipeline getting worse. The CLI fills it from setup.
	Components map[string]string
}

// Component keys each evaluation depends on.
var evalComponents = map[string][]string{
	"retrieval":    {"retriever", "embedder", "chunker"},
	"faithfulness": {"retriever", "embedder", "chunker", "generator", "judge"},
	"correctness":  {"retriever", "embedder", "chunker", "generator", "judge"},
}

// CorrectnessCase is the correctness score of one case, from AccuracyEval.
type CorrectnessCase struct {
	ID       string `json:"id"`
	Query    string `json:"query"`
	Answer   string `json:"answer"`
	Expected string `json:"expected"`
	Score    int    `json:"score"`
	Reason   string `json:"reason"`
	// Error is set when generating or judging failed even after a retry.
	// The case is left out of the average.
	Error string `json:"error,omitempty"`
}

// CorrectnessResult is the correctness of the cases with an expected answer.
type CorrectnessResult struct {
	Cases    []CorrectnessCase `json:"cases"`
	AvgScore float64           `json:"avg_score"`
}

// GateResult is one metric checked against a limit.
type GateResult struct {
	Eval   string  `json:"eval"`
	Metric string  `json:"metric"`
	Value  float64 `json:"value"`
	// Kind is "min" or "max_drop".
	Kind  string  `json:"kind"`
	Limit float64 `json:"limit"`
	// Baseline is the baseline value over the shared cases, for max_drop.
	// Value is then over the shared cases too.
	Baseline float64 `json:"baseline,omitempty"`
	Passed   bool    `json:"passed"`
	Note     string  `json:"note,omitempty"`
}

// BaselineDiff says how the cases of this run and the baseline overlap.
type BaselineDiff struct {
	Shared  int      `json:"shared"`
	Added   []string `json:"added,omitempty"`
	Removed []string `json:"removed,omitempty"`
}

// SuiteResult is the outcome of a suite run. Its JSON is also the baseline
// format.
type SuiteResult struct {
	Profile      string              `json:"profile"`
	Passed       bool                `json:"passed"`
	ExitCode     int                 `json:"exit_code"`
	Check        *CheckReport        `json:"check,omitempty"`
	Retrieval    *RetrievalResult    `json:"retrieval,omitempty"`
	Faithfulness *FaithfulnessResult `json:"faithfulness,omitempty"`
	Correctness  *CorrectnessResult  `json:"correctness,omitempty"`
	Gates        []GateResult        `json:"gates"`
	Baseline     *BaselineDiff       `json:"baseline,omitempty"`
	// Components are Suite.Components, kept so a later run knows what
	// this one measured.
	Components map[string]string `json:"components,omitempty"`
}

// LoadSuiteResult reads a result written with --json, such as a baseline.
func LoadSuiteResult(path string) (*SuiteResult, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r SuiteResult
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("eval: %s is not a suite result: %w", path, err)
	}
	return &r, nil
}

// WriteJSON writes the result as indented JSON.
func (r *SuiteResult) WriteJSON(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// PromoteBaseline copies a passed result to the baseline file. Only passed
// results can become the baseline.
func PromoteBaseline(from, to string) error {
	r, err := LoadSuiteResult(from)
	if err != nil {
		return err
	}
	if !r.Passed || r.ExitCode != ExitPassed {
		return fmt.Errorf("eval: %s did not pass (exit code %d); only a passed run can become the baseline", from, r.ExitCode)
	}
	return r.WriteJSON(to)
}

// Run runs the profile. An error means the run could not finish
// (ExitError); otherwise the result's ExitCode says what to tell CI.
func (s *Suite) Run(ctx context.Context) (*SuiteResult, error) {
	if s.Config == nil {
		return nil, errors.New("eval: Suite needs a Config")
	}
	p, ok := s.Config.Profiles[s.Profile]
	if !ok {
		names := make([]string, 0, len(s.Config.Profiles))
		for n := range s.Config.Profiles {
			names = append(names, n)
		}
		sort.Strings(names)
		return nil, fmt.Errorf("eval: no profile %q in the suite; profiles: %s", s.Profile, strings.Join(names, ", "))
	}
	golden := s.Golden
	if golden == nil {
		var err error
		if golden, err = LoadGoldenSet(s.Config.Golden); err != nil {
			return nil, err
		}
	}
	baseline := s.Baseline
	if baseline == nil && s.Config.Baseline != "" {
		b, err := LoadSuiteResult(s.Config.Baseline)
		switch {
		case err == nil:
			baseline = b
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}

	res := &SuiteResult{Profile: s.Profile, Gates: []GateResult{}, Components: s.Components}
	maxErrors := DefaultSuiteMaxErrorRate
	if p.MaxErrorRate != nil {
		maxErrors = *p.MaxErrorRate
	}

	if p.CheckGolden {
		if s.Chunks == nil {
			return nil, errors.New("eval: the profile checks the golden set, but the suite has no chunk source (--docs)")
		}
		lock, err := ReadLock(LockPath(s.Config.Golden))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		if res.Check, err = CheckGolden(ctx, golden, lock, s.Chunks); err != nil {
			return nil, err
		}
	}

	k := golden.k(0)
	if p.Retrieval != nil {
		k = golden.k(p.Retrieval.K)
	}
	cases := golden.Filter(p.Tags...)
	if len(cases) == 0 && (p.Retrieval != nil || p.Faithfulness != nil || p.Correctness != nil) {
		return nil, fmt.Errorf("eval: no golden case has the tags %v", p.Tags)
	}

	var hitsByCase map[string][]Hit
	if p.Retrieval != nil {
		if s.Retriever == nil {
			return nil, errors.New("eval: the profile runs retrieval, but the suite has no retriever")
		}
		r, err := (&RetrievalEval{Retriever: s.Retriever, Golden: golden, K: k, Tags: p.Tags, MaxErrorRate: maxErrors}).Run(ctx)
		if err != nil {
			return nil, err
		}
		res.Retrieval = r
		hitsByCase = map[string][]Hit{}
		for _, c := range r.Cases {
			if c.Error == "" {
				hitsByCase[c.ID] = c.Hits
			}
		}
	}

	if p.Faithfulness != nil || p.Correctness != nil {
		if err := s.runAnswers(ctx, p, cases, k, hitsByCase, maxErrors, res); err != nil {
			return nil, err
		}
	}

	res.Gates, res.Baseline = gateResults(p, res, baseline)
	res.Passed = true
	for _, g := range res.Gates {
		if !g.Passed {
			res.Passed = false
		}
	}
	switch {
	case res.Check != nil && res.Check.NeedsReview():
		res.Passed = false
		res.ExitCode = ExitNeedsReview
	case !res.Passed:
		res.ExitCode = ExitFailed
	default:
		res.ExitCode = ExitPassed
	}
	return res, nil
}

// runAnswers generates one answer per case, reusing the retrieval hits, and
// judges faithfulness and correctness on the same answer. A case that still
// fails after one retry is recorded with Error and left out of the scores,
// until more than maxErrors of the cases failed.
func (s *Suite) runAnswers(ctx context.Context, p Profile, cases []GoldenCase, k int, hitsByCase map[string][]Hit, maxErrors float64, res *SuiteResult) error {
	switch {
	case s.Retriever == nil:
		return errors.New("eval: the profile judges answers, but the suite has no retriever")
	case s.Generate == nil:
		return errors.New("eval: the profile judges answers, but the suite has no generator")
	case s.Judge == nil:
		return errors.New("eval: the profile judges answers, but the suite has no judge")
	}
	if p.Faithfulness != nil {
		res.Faithfulness = &FaithfulnessResult{}
	}
	if p.Correctness != nil {
		res.Correctness = &CorrectnessResult{}
	}
	var selected []GoldenCase
	withAnswer := 0
	for _, c := range cases {
		if p.Faithfulness == nil && c.ExpectedAnswer == "" {
			continue // nothing to judge
		}
		selected = append(selected, c)
		if c.ExpectedAnswer != "" {
			withAnswer++
		}
	}
	if p.Correctness != nil && withAnswer == 0 {
		return errors.New("eval: the profile checks correctness, but no selected case has an expected_answer")
	}
	faithBudget := &errorBudget{eval: "faithfulness", rate: maxErrors, total: len(selected)}
	correctBudget := &errorBudget{eval: "correctness", rate: maxErrors, total: withAnswer}

	for _, c := range selected {
		hits, reuse := hitsByCase[c.ID]
		var answer string
		genErr := retryOnce(ctx, func() error {
			var err error
			if reuse {
				answer, err = s.Generate(ctx, c.Query, hits)
				if err == nil && strings.TrimSpace(answer) == "" {
					err = errors.New("the generator returned an empty answer")
				}
				if err != nil {
					return fmt.Errorf("eval: generating the answer for case %q failed: %w", c.ID, err)
				}
				return nil
			}
			hits, answer, err = generateAnswer(ctx, s.Retriever, s.Generate, c, k)
			return err
		})
		if ctx.Err() != nil {
			return ctx.Err()
		}

		if p.Faithfulness != nil {
			fc, err := FaithfulnessCase{}, genErr
			if err == nil {
				err = retryOnce(ctx, func() (err error) {
					fc, err = JudgeFaithfulness(ctx, s.Judge, c, hits, answer)
					return err
				})
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := faithBudget.fail(err); err != nil {
					return err
				}
				fc = FaithfulnessCase{ID: c.ID, Query: c.Query, Error: err.Error()}
			}
			res.Faithfulness.Cases = append(res.Faithfulness.Cases, fc)
		}

		if p.Correctness != nil && c.ExpectedAnswer != "" {
			cc := CorrectnessCase{ID: c.ID, Query: c.Query, Answer: answer, Expected: c.ExpectedAnswer}
			err := genErr
			if err == nil {
				err = retryOnce(ctx, func() error {
					acc, err := (&AccuracyEval{Name: c.ID, Judge: s.Judge, Input: c.Query, ExpectedOutput: c.ExpectedAnswer}).RunWithOutput(ctx, answer)
					if err != nil {
						return fmt.Errorf("eval: judging the correctness of case %q failed: %w", c.ID, err)
					}
					cc.Score, cc.Reason = acc.Results[0].Score, acc.Results[0].Reason
					return nil
				})
			}
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if err := correctBudget.fail(err); err != nil {
					return err
				}
				cc.Error = err.Error()
			}
			res.Correctness.Cases = append(res.Correctness.Cases, cc)
		}
	}
	if res.Faithfulness != nil {
		res.Faithfulness.ComputeStats()
	}
	if res.Correctness != nil {
		res.Correctness.computeAverage()
	}
	return nil
}

// computeAverage averages the scores of the cases that did not fail.
func (r *CorrectnessResult) computeAverage() {
	total, n := 0, 0
	for _, c := range r.Cases {
		if c.Error == "" {
			total += c.Score
			n++
		}
	}
	r.AvgScore = 0
	if n > 0 {
		r.AvgScore = float64(total) / float64(n)
	}
}

// caseScores returns, for each metric of an evaluation, the per-case values.
func caseScores(r *SuiteResult, eval string) map[string]map[string]float64 {
	out := map[string]map[string]float64{}
	add := func(metric, id string, v float64) {
		if out[metric] == nil {
			out[metric] = map[string]float64{}
		}
		out[metric][id] = v
	}
	switch eval {
	case "retrieval":
		if r.Retrieval != nil {
			for _, c := range r.Retrieval.Cases {
				if c.Error != "" {
					continue
				}
				add("hit", c.ID, c.Hit)
				add("recall", c.ID, c.Recall)
				add("mrr", c.ID, c.RR)
				add("ndcg", c.ID, c.NDCG)
			}
		}
	case "faithfulness":
		if r.Faithfulness != nil {
			for _, c := range r.Faithfulness.Cases {
				if c.Error != "" {
					continue
				}
				add("score", c.ID, c.Score)
			}
		}
	case "correctness":
		if r.Correctness != nil {
			for _, c := range r.Correctness.Cases {
				if c.Error != "" {
					continue
				}
				add("avg_score", c.ID, float64(c.Score))
			}
		}
	}
	return out
}

// meanOver averages the values of the given case IDs.
func meanOver(values map[string]float64, ids []string) float64 {
	if len(ids) == 0 {
		return 0
	}
	sum := 0.0
	for _, id := range ids {
		sum += values[id]
	}
	return sum / float64(len(ids))
}

// epsilon absorbs float rounding when comparing scores with limits.
const epsilon = 1e-9

// gateResults checks every limit of the profile.
func gateResults(p Profile, res *SuiteResult, baseline *SuiteResult) ([]GateResult, *BaselineDiff) {
	type evalGate struct {
		name string
		gate *Gate
	}
	var evals []evalGate
	if p.Retrieval != nil {
		evals = append(evals, evalGate{"retrieval", &p.Retrieval.Gate})
	}
	if p.Faithfulness != nil {
		evals = append(evals, evalGate{"faithfulness", p.Faithfulness})
	}
	if p.Correctness != nil {
		evals = append(evals, evalGate{"correctness", p.Correctness})
	}

	var gates []GateResult
	var diff *BaselineDiff
	for _, eg := range evals {
		current := caseScores(res, eg.name)
		for _, metric := range gateMetrics[eg.name] {
			values := current[metric]
			ids := keys(values)
			if limit, ok := eg.gate.Min[metric]; ok {
				v := meanOver(values, ids)
				gates = append(gates, GateResult{Eval: eg.name, Metric: metric, Value: v, Kind: "min", Limit: limit, Passed: v+epsilon >= limit})
			}
			limit, ok := eg.gate.MaxDrop[metric]
			if !ok {
				continue
			}
			g := GateResult{Eval: eg.name, Metric: metric, Kind: "max_drop", Limit: limit, Passed: true}
			switch {
			case baseline == nil:
				g.Note = "no baseline yet"
			case eg.name == "retrieval" && baseline.Retrieval != nil && res.Retrieval != nil && baseline.Retrieval.K != res.Retrieval.K:
				g.Note = fmt.Sprintf("baseline used k=%d, this run k=%d: not compared", baseline.Retrieval.K, res.Retrieval.K)
			case componentNote(eg.name, res.Components, baseline.Components) != "":
				g.Note = componentNote(eg.name, res.Components, baseline.Components)
			default:
				base := caseScores(baseline, eg.name)[metric]
				shared := sharedIDs(values, base)
				if eg.name == "retrieval" && metric == "hit" {
					diff = baselineDiff(values, base, shared)
				}
				if len(shared) == 0 {
					g.Note = "no case in common with the baseline"
					break
				}
				g.Value, g.Baseline = meanOver(values, shared), meanOver(base, shared)
				g.Passed = g.Baseline-g.Value <= limit+epsilon
			}
			gates = append(gates, g)
		}
	}
	if diff == nil && baseline != nil && res.Retrieval != nil {
		cur := caseScores(res, "retrieval")["hit"]
		base := caseScores(baseline, "retrieval")["hit"]
		diff = baselineDiff(cur, base, sharedIDs(cur, base))
	}
	return gates, diff
}

// componentNote says which component of an evaluation differs from the
// baseline, or "" when they match. A component either side did not record
// is not compared, so baselines from before components were saved still
// work.
func componentNote(eval string, cur, base map[string]string) string {
	var diffs []string
	for _, key := range evalComponents[eval] {
		a, b := cur[key], base[key]
		if a != "" && b != "" && a != b {
			diffs = append(diffs, fmt.Sprintf("%s %s, this run %s", key, b, a))
		}
	}
	if len(diffs) == 0 {
		return ""
	}
	return "baseline used " + strings.Join(diffs, "; ") + ": not compared"
}

func keys(m map[string]float64) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func sharedIDs(a, b map[string]float64) []string {
	var out []string
	for id := range a {
		if _, ok := b[id]; ok {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func baselineDiff(cur, base map[string]float64, shared []string) *BaselineDiff {
	d := &BaselineDiff{Shared: len(shared)}
	for id := range cur {
		if _, ok := base[id]; !ok {
			d.Added = append(d.Added, id)
		}
	}
	for id := range base {
		if _, ok := cur[id]; !ok {
			d.Removed = append(d.Removed, id)
		}
	}
	sort.Strings(d.Added)
	sort.Strings(d.Removed)
	return d
}

// failedCases counts the cases of every evaluation that failed.
func (r *SuiteResult) failedCases() int {
	n := 0
	if r.Retrieval != nil {
		n += len(r.Retrieval.Failed)
	}
	if r.Faithfulness != nil {
		n += len(r.Faithfulness.Failed)
	}
	if r.Correctness != nil {
		for _, c := range r.Correctness.Cases {
			if c.Error != "" {
				n++
			}
		}
	}
	return n
}

// verdict is the one-line outcome.
func (r *SuiteResult) verdict() string {
	switch r.ExitCode {
	case ExitPassed:
		return "PASSED"
	case ExitNeedsReview:
		return "NEEDS REVIEW: the golden set must be checked by a person"
	default:
		return "FAILED"
	}
}

// Print writes the text report: gates, baseline comparison, the golden set
// check and the cases that went wrong. It is colored when w is a terminal
// (see UseColor).
func (r *SuiteResult) Print(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	r.PrintColor(w, UseColor(w))
}

// PrintColor writes the text report, with ANSI colors when color is true.
func (r *SuiteResult) PrintColor(w io.Writer, color bool) {
	if w == nil {
		w = os.Stdout
	}
	st := textStyle{color: color}
	fmt.Fprintf(w, "%s %s: %s\n\n", st.bold("Profile"), st.bold(r.Profile), st.verdict(r.ExitCode, r.verdict()))
	if r.Check != nil && r.Check.NeedsReview() {
		r.Check.print(w, st)
		fmt.Fprintln(w)
	}
	for _, g := range r.Gates {
		mark := st.mark(g.Passed)
		switch {
		case g.Kind == "min":
			fmt.Fprintf(w, "  %s %-12s %-9s %.3f  %s\n", mark, g.Eval, g.Metric, g.Value, st.dim(fmt.Sprintf("(min %.3f)", g.Limit)))
		case g.Note != "":
			fmt.Fprintf(w, "  %s %-12s %-9s %s\n", mark, g.Eval, g.Metric, st.dim(g.Note))
		default:
			fmt.Fprintf(w, "  %s %-12s %-9s %.3f vs baseline %.3f  %s\n", mark, g.Eval, g.Metric, g.Value, g.Baseline,
				st.dim(fmt.Sprintf("(drop %+.3f, max %.3f)", g.Baseline-g.Value, g.Limit)))
		}
	}
	if b := r.Baseline; b != nil {
		fmt.Fprintf(w, "\n  %s\n", st.dim(fmt.Sprintf("baseline: %d cases in common, %d new, %d gone", b.Shared, len(b.Added), len(b.Removed))))
	}
	if r.Retrieval != nil {
		fmt.Fprintln(w)
		r.Retrieval.printSummary(w, st)
	}
	if r.Faithfulness != nil {
		fmt.Fprintln(w)
		r.Faithfulness.printSummary(w, st)
	}
	if r.Correctness != nil {
		c := r.Correctness
		fmt.Fprintf(w, "\n%s %s\n", st.bold("Correctness:"), fmt.Sprintf("%d cases, average %.2f of 10", len(c.Cases), c.AvgScore))
		fmt.Fprintf(w, "  %-10s %5.2f  %s\n", "score", c.AvgScore, st.bar(c.AvgScore/10))
		for _, cc := range c.Cases {
			if cc.Error != "" {
				fmt.Fprintf(w, "  %s failed, left out of the average: %s\n", st.red(cc.ID), truncate(cc.Error, 300))
				continue
			}
			if cc.Score < 7 {
				fmt.Fprintf(w, "  %s scored %d: %s\n", st.yellow(cc.ID), cc.Score, truncate(cc.Reason, 300))
			}
		}
	}
}

// Markdown returns a table ready to post as a pull request comment.
func (r *SuiteResult) Markdown() string {
	var b strings.Builder
	icon := "✅"
	switch r.ExitCode {
	case ExitFailed:
		icon = "❌"
	case ExitNeedsReview:
		icon = "⚠️"
	}
	fmt.Fprintf(&b, "### %s RAG eval `%s`: %s\n\n", icon, r.Profile, r.verdict())
	if len(r.Gates) > 0 {
		b.WriteString("| Eval | Metric | Value | Limit | Baseline | |\n|---|---|---|---|---|---|\n")
		for _, g := range r.Gates {
			mark := "✅"
			if !g.Passed {
				mark = "❌"
			}
			value, base := fmt.Sprintf("%.3f", g.Value), ""
			limit := fmt.Sprintf("min %.3f", g.Limit)
			if g.Kind == "max_drop" {
				limit = fmt.Sprintf("max drop %.3f", g.Limit)
				if g.Note != "" {
					value, base = "", g.Note
				} else {
					base = fmt.Sprintf("%.3f", g.Baseline)
				}
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", g.Eval, g.Metric, value, limit, base, mark)
		}
	}
	if r.Check != nil && r.Check.NeedsReview() {
		b.WriteString("\n**The golden set needs review:**\n\n| Chunk | State | Cases | Now at |\n|---|---|---|---|\n")
		for _, e := range r.Check.Entries {
			if e.State != ChunkOK {
				fmt.Fprintf(&b, "| `%s` | %s | %s | %s |\n", e.ChunkID, e.State, strings.Join(e.Cases, ", "), e.SuggestedID)
			}
		}
	}
	if n := r.failedCases(); n > 0 {
		fmt.Fprintf(&b, "\n⚠️ %d cases failed after a retry and were left out of the metrics.\n", n)
	}
	if r.Retrieval != nil && len(r.Retrieval.Misses) > 0 {
		fmt.Fprintf(&b, "\n<details><summary>%d missed cases</summary>\n\n", len(r.Retrieval.Misses))
		for _, c := range r.Retrieval.Cases {
			if c.Hit == 0 && c.Error == "" {
				fmt.Fprintf(&b, "- `%s` %q returned %s\n", c.ID, c.Query, strings.Join(c.Retrieved, ", "))
			}
		}
		b.WriteString("\n</details>\n")
	}
	return b.String()
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
