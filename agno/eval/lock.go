package eval

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/devalexandre/agno-golang/agno/document"
)

// LockVersion is the format version written to golden.lock files.
const LockVersion = 1

// GoldenLock records a fingerprint of every chunk a golden set cites, so a
// change to the documents cannot silently make the golden set wrong. It is
// written by LockGolden and kept next to the golden set (see LockPath).
type GoldenLock struct {
	Version int `json:"version"`
	// Chunks maps each chunk ID to "sha256:<hex>" of its normalized text.
	Chunks map[string]string `json:"chunks"`
}

// LockPath returns the lock file of a golden set: golden.yaml -> golden.lock.
func LockPath(goldenPath string) string {
	return strings.TrimSuffix(goldenPath, filepath.Ext(goldenPath)) + ".lock"
}

// NormalizeChunk collapses every run of whitespace, line breaks included,
// into one space and trims the ends, so reformatting does not change a hash.
func NormalizeChunk(text string) string {
	return strings.Join(strings.Fields(text), " ")
}

// HashChunk returns "sha256:<hex>" of the normalized text.
func HashChunk(text string) string {
	sum := sha256.Sum256([]byte(NormalizeChunk(text)))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// ReadLock reads a lock file. A missing file returns an error that matches
// os.ErrNotExist.
func ReadLock(path string) (*GoldenLock, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var l GoldenLock
	if err := json.Unmarshal(data, &l); err != nil {
		return nil, fmt.Errorf("eval: lock file %s is not valid JSON: %w", path, err)
	}
	if l.Version != LockVersion {
		return nil, fmt.Errorf("eval: lock file %s has version %d, this agno-eval reads version %d", path, l.Version, LockVersion)
	}
	if l.Chunks == nil {
		l.Chunks = map[string]string{}
	}
	return &l, nil
}

// WriteLock writes a lock file with sorted keys, so its diff in a pull
// request shows exactly which chunks changed.
func WriteLock(path string, l *GoldenLock) error {
	data, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// ChunkSource returns the current text of every chunk, by ID. It must split
// the documents exactly as the indexer does, or the IDs will not match.
type ChunkSource interface {
	Chunks(ctx context.Context) (map[string]string, error)
}

// ChunkSourceFunc adapts a function to ChunkSource.
type ChunkSourceFunc func(ctx context.Context) (map[string]string, error)

// Chunks calls f.
func (f ChunkSourceFunc) Chunks(ctx context.Context) (map[string]string, error) { return f(ctx) }

// DirOption configures FromDir.
type DirOption func(*dirSource)

// WithExtensions sets the file extensions FromDir reads. Default: .md,
// .markdown, .mdx and .txt.
func WithExtensions(exts ...string) DirOption {
	return func(d *dirSource) { d.exts = exts }
}

// WithChunkID sets how FromDir names chunks: path is relative to the root,
// with forward slashes, and n counts the file's non-empty chunks from 0.
// Default: "path#n". AgnoChunkID gives the names
// the agno chunking strategies use when the document ID is its path.
func WithChunkID(id func(path string, n int) string) DirOption {
	return func(d *dirSource) { d.id = id }
}

// AgnoChunkID names chunks like agno's chunking strategies do for a document
// whose ID is its path: "path_chunk_n".
func AgnoChunkID(path string, n int) string { return fmt.Sprintf("%s_chunk_%d", path, n) }

type dirSource struct {
	root  string
	chunk func(string) []string
	exts  []string
	id    func(string, int) string
}

// FromDir reads the files under root and splits each with chunk, which must
// be the indexer's own chunker. Hidden files and directories are skipped.
func FromDir(root string, chunk func(text string) []string, opts ...DirOption) ChunkSource {
	d := &dirSource{root: root, chunk: chunk, exts: []string{".md", ".markdown", ".mdx", ".txt"},
		id: func(path string, n int) string { return fmt.Sprintf("%s#%d", path, n) }}
	for _, o := range opts {
		o(d)
	}
	return d
}

func (d *dirSource) Chunks(ctx context.Context) (map[string]string, error) {
	if d.chunk == nil {
		return nil, errors.New("eval: FromDir needs a chunk function")
	}
	out := map[string]string{}
	err := filepath.WalkDir(d.root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		name := entry.Name()
		if path != d.root && strings.HasPrefix(name, ".") {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !d.wanted(name) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(d.root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		n := 0
		for _, piece := range d.chunk(string(data)) {
			if strings.TrimSpace(piece) == "" {
				continue
			}
			out[d.id(rel, n)] = piece
			n++
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("eval: read chunks from %s: %w", d.root, err)
	}
	return out, nil
}

func (d *dirSource) wanted(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	for _, e := range d.exts {
		if strings.ToLower(e) == ext {
			return true
		}
	}
	return false
}

// SplitParagraphs splits text on blank lines. It is the simplest chunker,
// for documents indexed one paragraph per chunk.
func SplitParagraphs(text string) []string {
	return regexp.MustCompile(`\n[ \t]*\n`).Split(strings.ReplaceAll(text, "\r\n", "\n"), -1)
}

// ChunkerFromStrategy turns an agno chunking strategy into the chunk
// function FromDir takes, so the lock uses the same split as the indexer.
func ChunkerFromStrategy(s document.ChunkingStrategy) func(string) []string {
	return func(text string) []string {
		docs, err := s.Chunk(&document.Document{Content: text})
		if err != nil {
			return nil
		}
		out := make([]string, 0, len(docs))
		for _, d := range docs {
			out = append(out, d.Content)
		}
		return out
	}
}

// LockGolden fingerprints every chunk the golden set cites. A cited chunk
// that does not exist is an error: fix the golden set before locking it.
func LockGolden(ctx context.Context, g *GoldenSet, src ChunkSource) (*GoldenLock, error) {
	current, err := src.Chunks(ctx)
	if err != nil {
		return nil, err
	}
	l := &GoldenLock{Version: LockVersion, Chunks: map[string]string{}}
	var missing []string
	for _, id := range g.RelevantIDs() {
		text, ok := current[id]
		if !ok {
			missing = append(missing, id)
			continue
		}
		l.Chunks[id] = HashChunk(text)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("eval: the golden set cites chunks that do not exist: %s; check the IDs or the chunker", strings.Join(missing, ", "))
	}
	return l, nil
}

// ChunkState is the state of a cited chunk, comparing the lock with the
// current documents.
type ChunkState string

const (
	// ChunkOK means the text did not change.
	ChunkOK ChunkState = "ok"
	// ChunkChanged means the ID exists but its text changed.
	ChunkChanged ChunkState = "changed"
	// ChunkMoved means the text is now under another ID, for example after
	// a paragraph was inserted earlier in the file.
	ChunkMoved ChunkState = "moved"
	// ChunkMissing means neither the ID nor the text exists anymore.
	ChunkMissing ChunkState = "missing"
	// ChunkUnlocked means the golden set cites the chunk but the lock does
	// not have it: run lock.
	ChunkUnlocked ChunkState = "unlocked"
)

// CheckEntry is the state of one cited chunk.
type CheckEntry struct {
	ChunkID string     `json:"chunk_id"`
	State   ChunkState `json:"state"`
	// Cases are the golden cases that cite the chunk.
	Cases []string `json:"cases"`
	// SuggestedID is the chunk's new ID when it moved. Candidates lists
	// every ID with the same text, when there is more than one.
	SuggestedID string   `json:"suggested_id,omitempty"`
	Candidates  []string `json:"candidates,omitempty"`
}

// CheckReport is the result of CheckGolden.
type CheckReport struct {
	Entries []CheckEntry `json:"entries"`
	// Stale are lock entries the golden set no longer cites. They need no
	// review; the next lock drops them.
	Stale []string `json:"stale,omitempty"`
}

// NeedsReview reports whether any cited chunk is not ok.
func (r *CheckReport) NeedsReview() bool {
	for _, e := range r.Entries {
		if e.State != ChunkOK {
			return true
		}
	}
	return false
}

// Count returns how many entries are in state s.
func (r *CheckReport) Count(s ChunkState) int {
	n := 0
	for _, e := range r.Entries {
		if e.State == s {
			n++
		}
	}
	return n
}

// CheckGolden compares the lock with the current chunks. lock may be nil,
// which makes every chunk unlocked.
func CheckGolden(ctx context.Context, g *GoldenSet, lock *GoldenLock, src ChunkSource) (*CheckReport, error) {
	current, err := src.Chunks(ctx)
	if err != nil {
		return nil, err
	}
	if lock == nil {
		lock = &GoldenLock{Version: LockVersion, Chunks: map[string]string{}}
	}
	byHash := map[string][]string{}
	for id, text := range current {
		h := HashChunk(text)
		byHash[h] = append(byHash[h], id)
	}
	for _, ids := range byHash {
		sort.Strings(ids)
	}
	citedBy := map[string][]string{}
	for _, c := range g.Cases {
		for _, r := range c.Relevant {
			citedBy[r.ID] = append(citedBy[r.ID], c.ID)
		}
	}

	report := &CheckReport{}
	for _, id := range g.RelevantIDs() {
		e := CheckEntry{ChunkID: id, Cases: citedBy[id]}
		locked, isLocked := lock.Chunks[id]
		text, exists := current[id]
		switch {
		case !isLocked:
			e.State = ChunkUnlocked
		case exists && HashChunk(text) == locked:
			e.State = ChunkOK
		case len(byHash[locked]) > 0:
			// The same text lives under another ID. This comes before
			// "changed" because inserting a paragraph shifts the numbers:
			// the old ID still exists, now holding other text.
			e.State = ChunkMoved
			e.Candidates = byHash[locked]
			e.SuggestedID = nearestID(id, e.Candidates)
			if len(e.Candidates) == 1 {
				e.Candidates = nil
			}
		case exists:
			e.State = ChunkChanged
		default:
			e.State = ChunkMissing
		}
		report.Entries = append(report.Entries, e)
	}
	for id := range lock.Chunks {
		if _, ok := citedBy[id]; !ok {
			report.Stale = append(report.Stale, id)
		}
	}
	sort.Strings(report.Stale)
	return report, nil
}

// nearestID picks, among candidates, one from the same file as old when
// there is one, else the first.
func nearestID(old string, candidates []string) string {
	prefix := chunkFile(old)
	for _, c := range candidates {
		if chunkFile(c) == prefix {
			return c
		}
	}
	return candidates[0]
}

// chunkFile strips the chunk number from an ID: "a.md#3" -> "a.md",
// "a.md_chunk_3" -> "a.md".
func chunkFile(id string) string {
	if i := strings.LastIndex(id, "#"); i >= 0 {
		return id[:i]
	}
	if i := strings.LastIndex(id, "_chunk_"); i >= 0 {
		return id[:i]
	}
	return id
}

// Print writes the chunks that need review, or a one-line all-clear.
func (r *CheckReport) Print(w io.Writer) {
	if w == nil {
		w = os.Stdout
	}
	if !r.NeedsReview() {
		fmt.Fprintf(w, "Golden set ok: %d chunks unchanged.\n", len(r.Entries))
		if len(r.Stale) > 0 {
			fmt.Fprintf(w, "%d lock entries are no longer cited; the next lock removes them.\n", len(r.Stale))
		}
		return
	}
	fmt.Fprintf(w, "The golden set needs review: %d changed, %d moved, %d missing, %d unlocked.\n\n",
		r.Count(ChunkChanged), r.Count(ChunkMoved), r.Count(ChunkMissing), r.Count(ChunkUnlocked))
	for _, e := range r.Entries {
		if e.State == ChunkOK {
			continue
		}
		fmt.Fprintf(w, "  %-9s %s  (cases: %s)\n", e.State, e.ChunkID, strings.Join(e.Cases, ", "))
		switch e.State {
		case ChunkMoved:
			fmt.Fprintf(w, "            now at %s", e.SuggestedID)
			if len(e.Candidates) > 1 {
				fmt.Fprintf(w, " (same text also at %s)", strings.Join(e.Candidates, ", "))
			}
			fmt.Fprintln(w)
		case ChunkChanged:
			fmt.Fprintln(w, "            the text changed: confirm the answer is still there")
		case ChunkMissing:
			fmt.Fprintln(w, "            no chunk has this ID or this text anymore")
		case ChunkUnlocked:
			fmt.Fprintln(w, "            not in the lock yet")
		}
	}
	fmt.Fprintln(w, "\nReview the cases, update relevant or expected_answer in the golden set, then run lock.")
}
