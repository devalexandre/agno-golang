// Command agno-eval runs the RAG evaluations of agno/eval from a suite file,
// for local runs and CI.
//
//	agno-eval lock     [--suite evals/suite.yaml] [--golden g.yaml] [--docs dir]
//	agno-eval check    [--suite ...] [--golden ...] [--docs ...] [--json out.json]
//	agno-eval run      [--suite ...] [--profile pr] [--json out.json] [--markdown out.md]
//	agno-eval baseline --from out.json [--suite ...] [--to baseline.json]
//	agno-eval new-case "question" [--suite ...] [--k 10]
//
// Exit codes: 0 passed, 1 a metric failed, 2 the run failed, 3 the golden
// set needs review. A path of "-" writes to standard output.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/devalexandre/agno-golang/agno/eval"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdout, os.Stderr))
}

const usage = `agno-eval evaluates a RAG pipeline against a golden set.

Commands:
  lock      fingerprint the chunks the golden set cites (writes golden.lock)
  check     compare the cited chunks with the lock; exit 3 if any changed
  run       run a suite profile; exit 0 passed, 1 failed, 2 error, 3 review
  baseline  promote a passed run (--json output) to the baseline
  new-case  show the top chunks for a question, to write a golden case

Run "agno-eval <command> -h" for the flags.
`

// run is main without os.Exit, for tests.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(stderr, usage)
		if len(args) == 0 {
			return eval.ExitError
		}
		return eval.ExitPassed
	}
	cmd, args := args[0], args[1:]
	var code int
	var err error
	switch cmd {
	case "lock":
		code, err = cmdLock(ctx, args, stdout, stderr)
	case "check":
		code, err = cmdCheck(ctx, args, stdout, stderr)
	case "run":
		code, err = cmdRun(ctx, args, stdout, stderr)
	case "baseline":
		code, err = cmdBaseline(args, stdout, stderr)
	case "new-case":
		code, err = cmdNewCase(ctx, args, stdout, stderr)
	default:
		err = fmt.Errorf("unknown command %q\n\n%s", cmd, usage)
	}
	if errors.Is(err, flag.ErrHelp) {
		return eval.ExitPassed
	}
	if err != nil {
		fmt.Fprintln(stderr, "agno-eval:", err)
		return eval.ExitError
	}
	return code
}

// common are the flags every command takes.
type common struct {
	suite, golden, docs, color string
}

// useColor resolves --color: always, never, or auto (color when out is a
// terminal and NO_COLOR is unset).
func (c *common) useColor(out io.Writer) (bool, error) {
	switch c.color {
	case "", "auto":
		return eval.UseColor(out), nil
	case "always":
		return true, nil
	case "never":
		return false, nil
	}
	return false, fmt.Errorf("--color must be auto, always or never, not %q", c.color)
}

func newFlags(name string, stderr io.Writer, c *common) *flag.FlagSet {
	fs := flag.NewFlagSet("agno-eval "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&c.suite, "suite", "evals/suite.yaml", "suite file")
	fs.StringVar(&c.golden, "golden", "", "golden set (default: the suite's golden)")
	fs.StringVar(&c.docs, "docs", "", "directory of the documents (default: the suite's setup.docs)")
	fs.StringVar(&c.color, "color", "auto", "color the report: auto, always or never")
	return fs
}

// parse parses flags that may come before or after the positional
// arguments, so `new-case "question" --k 5` works.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return positional, nil
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

// loadConfig reads the suite. Without a suite file, lock and check still
// work from --golden and --docs, so allowMissing lets them go on.
func (c *common) loadConfig(allowMissing bool) (*eval.SuiteConfig, error) {
	cfg, err := eval.LoadSuiteConfig(c.suite)
	if err != nil {
		if allowMissing && errors.Is(err, os.ErrNotExist) && c.golden != "" {
			cfg = &eval.SuiteConfig{Golden: c.golden}
		} else {
			return nil, err
		}
	}
	if c.golden != "" {
		cfg.Golden = c.golden
	}
	if c.docs != "" {
		if cfg.Setup == nil {
			cfg.Setup = &eval.SuiteSetup{}
		}
		cfg.Setup.Docs = c.docs
	}
	return cfg, nil
}

func cmdLock(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	var c common
	fs := newFlags("lock", stderr, &c)
	if _, err := parse(fs, args); err != nil {
		return 0, err
	}
	cfg, err := c.loadConfig(true)
	if err != nil {
		return 0, err
	}
	g, err := eval.LoadGoldenSet(cfg.Golden)
	if err != nil {
		return 0, err
	}
	src, err := chunkSource(cfg.Setup)
	if err != nil {
		return 0, err
	}
	lock, err := eval.LockGolden(ctx, g, src)
	if err != nil {
		return 0, err
	}
	path := eval.LockPath(cfg.Golden)
	if err := eval.WriteLock(path, lock); err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "locked %d chunks of %d cases in %s\n", len(lock.Chunks), len(g.Cases), path)
	return eval.ExitPassed, nil
}

func cmdCheck(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	var c common
	fs := newFlags("check", stderr, &c)
	jsonOut := fs.String("json", "", "write the report as JSON to this file")
	if _, err := parse(fs, args); err != nil {
		return 0, err
	}
	cfg, err := c.loadConfig(true)
	if err != nil {
		return 0, err
	}
	g, err := eval.LoadGoldenSet(cfg.Golden)
	if err != nil {
		return 0, err
	}
	src, err := chunkSource(cfg.Setup)
	if err != nil {
		return 0, err
	}
	lock, err := eval.ReadLock(eval.LockPath(cfg.Golden))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	report, err := eval.CheckGolden(ctx, g, lock, src)
	if err != nil {
		return 0, err
	}
	if *jsonOut != "" {
		if err := writeJSON(*jsonOut, stdout, report); err != nil {
			return 0, err
		}
	}
	if *jsonOut != "-" {
		color, err := c.useColor(stdout)
		if err != nil {
			return 0, err
		}
		report.PrintColor(stdout, color)
	}
	if report.NeedsReview() {
		return eval.ExitNeedsReview, nil
	}
	return eval.ExitPassed, nil
}

func cmdRun(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	var c common
	fs := newFlags("run", stderr, &c)
	profile := fs.String("profile", "pr", "suite profile to run")
	jsonOut := fs.String("json", "", "write the result as JSON to this file (the baseline format)")
	mdOut := fs.String("markdown", "", "write a markdown report to this file, for a pull request comment")
	if _, err := parse(fs, args); err != nil {
		return 0, err
	}
	if *jsonOut == "-" && *mdOut == "-" {
		return 0, errors.New("--json and --markdown cannot both write to standard output")
	}
	color, err := c.useColor(stdout)
	if err != nil {
		return 0, err
	}
	cfg, err := c.loadConfig(false)
	if err != nil {
		return 0, err
	}
	p, ok := cfg.Profiles[*profile]
	if !ok {
		return 0, fmt.Errorf("no profile %q in %s", *profile, c.suite)
	}
	s, err := buildSuite(cfg, *profile, p)
	if err != nil {
		return 0, err
	}
	res, err := s.Run(ctx)
	if err != nil {
		return 0, err
	}
	if *jsonOut != "" {
		if err := writeJSON(*jsonOut, stdout, res); err != nil {
			return 0, err
		}
	}
	if *mdOut != "" {
		if err := writeText(*mdOut, stdout, res.Markdown()); err != nil {
			return 0, err
		}
	}
	if *jsonOut != "-" && *mdOut != "-" {
		res.PrintColor(stdout, color)
	}
	return res.ExitCode, nil
}

func cmdBaseline(args []string, stdout, stderr io.Writer) (int, error) {
	var c common
	fs := newFlags("baseline", stderr, &c)
	from := fs.String("from", "", "result of a passed run, written by run --json")
	to := fs.String("to", "", "baseline file (default: the suite's baseline)")
	if _, err := parse(fs, args); err != nil {
		return 0, err
	}
	if *from == "" {
		return 0, errors.New("baseline needs --from, the --json output of a passed run")
	}
	dest := *to
	if dest == "" {
		cfg, err := c.loadConfig(false)
		if err != nil {
			return 0, fmt.Errorf("%w (or pass --to)", err)
		}
		if cfg.Baseline == "" {
			return 0, fmt.Errorf("%s has no baseline path; pass --to", c.suite)
		}
		dest = cfg.Baseline
	}
	if err := eval.PromoteBaseline(*from, dest); err != nil {
		return 0, err
	}
	fmt.Fprintf(stdout, "baseline %s updated from %s\n", dest, *from)
	return eval.ExitPassed, nil
}

func cmdNewCase(ctx context.Context, args []string, stdout, stderr io.Writer) (int, error) {
	var c common
	fs := newFlags("new-case", stderr, &c)
	k := fs.Int("k", 10, "how many chunks to show")
	rest, err := parse(fs, args)
	if err != nil {
		return 0, err
	}
	if len(rest) != 1 || strings.TrimSpace(rest[0]) == "" {
		return 0, errors.New(`new-case needs one question in quotes: agno-eval new-case "how do I deploy?"`)
	}
	question := rest[0]
	cfg, err := c.loadConfig(false)
	if err != nil {
		return 0, err
	}
	r, err := retriever(cfg.Setup)
	if err != nil {
		return 0, err
	}
	hits, err := r.Retrieve(ctx, question, *k)
	if err != nil {
		return 0, fmt.Errorf("search failed: %w", err)
	}
	if len(hits) == 0 {
		fmt.Fprintln(stdout, "No chunk matched. Is the collection indexed?")
		return eval.ExitPassed, nil
	}
	fmt.Fprintf(stdout, "Top %d chunks for %q. Mark the ones that answer it:\n\n", len(hits), question)
	for i, h := range hits {
		fmt.Fprintf(stdout, "%2d. %s  (score %.3f)\n    %s\n\n", i+1, h.ID, h.Score, preview(h.Content, 240))
	}
	fmt.Fprintf(stdout, "Paste into %s, uncomment the chunks that answer the question and grade them\n(3 answers it fully, 2 mostly, 1 helps). Read each one: a chunk is relevant\nbecause it answers, not because the search returned it.\n\n", cfg.Golden)
	fmt.Fprintf(stdout, "  - id: %s\n    query: %q\n    relevant:\n", slug(question), question)
	for _, h := range hits {
		fmt.Fprintf(stdout, "      # - { id: %q, grade: 3 }\n", h.ID)
	}
	fmt.Fprintf(stdout, "    # expected_answer: ...\n    tags: [smoke]\n\nThen run: agno-eval lock --suite %s\n", c.suite)
	return eval.ExitPassed, nil
}

var nonWord = regexp.MustCompile(`[^\p{L}\p{N}]+`)

// slug makes a case id from the question.
func slug(s string) string {
	words := strings.Fields(nonWord.ReplaceAllString(strings.ToLower(s), " "))
	if len(words) > 6 {
		words = words[:6]
	}
	if len(words) == 0 {
		return "new-case"
	}
	return strings.Join(words, "-")
}

func preview(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
