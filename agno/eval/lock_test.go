package eval

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// paragraphs splits on blank lines, like a simple indexer.
func paragraphs(text string) []string { return strings.Split(text, "\n\n") }

func writeDocs(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(root, name)
		os.MkdirAll(filepath.Dir(path), 0o755)
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestHashChunk(t *testing.T) {
	base := HashChunk("Deploy with make deploy.\nIt publishes to Cloud Run.")
	if HashChunk("  Deploy with   make deploy.\n\n   It publishes to\tCloud Run.  ") != base {
		t.Error("whitespace changes changed the hash")
	}
	if HashChunk("Deploy with make release.\nIt publishes to Cloud Run.") == base {
		t.Error("a different word kept the hash")
	}
	if !strings.HasPrefix(base, "sha256:") || len(base) != len("sha256:")+64 {
		t.Errorf("hash format: %s", base)
	}
	if LockPath("evals/golden.yaml") != "evals/golden.lock" {
		t.Error("LockPath")
	}
}

func TestFromDir(t *testing.T) {
	root := t.TempDir()
	writeDocs(t, root, map[string]string{
		"deploy/cloud-run.md": "intro\n\nstep one\n\n\n\nstep two",
		"notes.txt":           "only",
		"image.png":           "binary",
		".git/HEAD.md":        "hidden",
	})
	chunks, err := FromDir(root, paragraphs).Chunks(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"deploy/cloud-run.md#0": "intro", "deploy/cloud-run.md#1": "step one", "deploy/cloud-run.md#2": "step two",
		"notes.txt#0": "only",
	}
	if len(chunks) != len(want) {
		t.Fatalf("chunks = %v", chunks)
	}
	for id, text := range want {
		if strings.TrimSpace(chunks[id]) != text {
			t.Errorf("%s = %q, want %q", id, chunks[id], text)
		}
	}
	agno, _ := FromDir(root, paragraphs, WithChunkID(AgnoChunkID), WithExtensions(".txt")).Chunks(context.Background())
	if len(agno) != 1 || agno["notes.txt_chunk_0"] != "only" {
		t.Errorf("custom IDs = %v", agno)
	}
	if _, err := FromDir(filepath.Join(root, "nope"), paragraphs).Chunks(context.Background()); err == nil {
		t.Error("missing root accepted")
	}
}

func goldenCiting(t *testing.T, ids ...string) *GoldenSet {
	t.Helper()
	g := &GoldenSet{Name: "t"}
	for i, id := range ids {
		g.Cases = append(g.Cases, GoldenCase{ID: "case" + string(rune('a'+i)), Query: "q", Relevant: []GoldenRelevant{{ID: id}}})
	}
	return g
}

func TestLockAndCheck(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	writeDocs(t, root, map[string]string{
		"deploy.md": "Deploy intro.\n\nRun make deploy to publish to Cloud Run.\n\nIt takes five minutes.",
		"rules.md":  "Discounts are capped at 10% per order.",
		"gone.md":   "This file will be deleted.",
	})
	src := FromDir(root, paragraphs)
	g := goldenCiting(t, "deploy.md#1", "deploy.md#2", "rules.md#0", "gone.md#0")

	lock, err := LockGolden(ctx, g, src)
	if err != nil {
		t.Fatal(err)
	}
	if len(lock.Chunks) != 4 || lock.Version != LockVersion {
		t.Fatalf("lock = %+v", lock)
	}
	lockPath := filepath.Join(root, "golden.lock")
	if err := WriteLock(lockPath, lock); err != nil {
		t.Fatal(err)
	}
	read, err := ReadLock(lockPath)
	if err != nil || len(read.Chunks) != 4 {
		t.Fatalf("ReadLock = %+v, %v", read, err)
	}

	report, err := CheckGolden(ctx, g, read, src)
	if err != nil {
		t.Fatal(err)
	}
	if report.NeedsReview() {
		t.Fatalf("fresh lock needs review: %+v", report.Entries)
	}

	// Reformat only whitespace: still ok.
	writeDocs(t, root, map[string]string{"rules.md": "Discounts are capped   at 10%\nper order.\n"})
	if r, _ := CheckGolden(ctx, g, read, src); r.NeedsReview() {
		t.Errorf("whitespace change needs review: %+v", r.Entries)
	}

	// Insert a paragraph at the top of deploy.md: both chunks shift by one.
	writeDocs(t, root, map[string]string{
		"deploy.md": "New warning paragraph.\n\nDeploy intro.\n\nRun make deploy to publish to Cloud Run.\n\nIt takes five minutes.",
		"rules.md":  "Discounts are capped at 15% per order.",
	})
	os.Remove(filepath.Join(root, "gone.md"))
	g.Cases = append(g.Cases, GoldenCase{ID: "new", Query: "q", Relevant: []GoldenRelevant{{ID: "deploy.md#0"}}})

	report, err = CheckGolden(ctx, g, read, src)
	if err != nil {
		t.Fatal(err)
	}
	states := map[string]CheckEntry{}
	for _, e := range report.Entries {
		states[e.ChunkID] = e
	}
	if e := states["deploy.md#1"]; e.State != ChunkMoved || e.SuggestedID != "deploy.md#2" {
		t.Errorf("deploy.md#1 = %+v, want moved to deploy.md#2", e)
	}
	if e := states["deploy.md#2"]; e.State != ChunkMoved || e.SuggestedID != "deploy.md#3" {
		t.Errorf("deploy.md#2 = %+v, want moved to deploy.md#3", e)
	}
	if e := states["rules.md#0"]; e.State != ChunkChanged {
		t.Errorf("rules.md#0 = %+v, want changed", e)
	}
	if e := states["gone.md#0"]; e.State != ChunkMissing || len(e.Cases) != 1 {
		t.Errorf("gone.md#0 = %+v, want missing", e)
	}
	if e := states["deploy.md#0"]; e.State != ChunkUnlocked {
		t.Errorf("deploy.md#0 = %+v, want unlocked", e)
	}
	if !report.NeedsReview() || report.Count(ChunkMoved) != 2 {
		t.Error("NeedsReview/Count")
	}
	var out bytes.Buffer
	report.Print(&out)
	for _, want := range []string{"2 moved", "now at deploy.md#2", "changed", "missing", "unlocked", "run lock"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("report misses %q:\n%s", want, out.String())
		}
	}

	// Locking again with a chunk that no longer exists fails clearly.
	if _, err := LockGolden(ctx, g, src); err == nil || !strings.Contains(err.Error(), "gone.md#0") {
		t.Errorf("lock with a missing chunk = %v", err)
	}
}

func TestCheckWithoutLockAndStale(t *testing.T) {
	ctx := context.Background()
	src := ChunkSourceFunc(func(context.Context) (map[string]string, error) {
		return map[string]string{"a#0": "x", "b#0": "y"}, nil
	})
	g := goldenCiting(t, "a#0")
	r, err := CheckGolden(ctx, g, nil, src)
	if err != nil || r.Count(ChunkUnlocked) != 1 {
		t.Errorf("no lock: %+v, %v", r, err)
	}
	lock := &GoldenLock{Version: 1, Chunks: map[string]string{"a#0": HashChunk("x"), "old#0": HashChunk("z")}}
	r, _ = CheckGolden(ctx, g, lock, src)
	if r.NeedsReview() || len(r.Stale) != 1 || r.Stale[0] != "old#0" {
		t.Errorf("stale: %+v", r)
	}
	if _, err := ReadLock(filepath.Join(t.TempDir(), "none.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing lock error = %v", err)
	}
	bad := filepath.Join(t.TempDir(), "v2.lock")
	os.WriteFile(bad, []byte(`{"version": 2, "chunks": {}}`), 0o644)
	if _, err := ReadLock(bad); err == nil {
		t.Error("unknown lock version accepted")
	}
}

func TestSplitParagraphs(t *testing.T) {
	got := SplitParagraphs("a\r\nb\r\n\r\nc\n  \nd")
	if len(got) != 3 || got[0] != "a\nb" || got[1] != "c" || got[2] != "d" {
		t.Errorf("got %q", got)
	}
}
