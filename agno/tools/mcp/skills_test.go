package mcp_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/devalexandre/agno-golang/agno/os/mcpserver"
	"github.com/devalexandre/agno-golang/agno/skill"
	mcptool "github.com/devalexandre/agno-golang/agno/tools/mcp"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func skillMD(name string) string {
	return "---\nname: " + name + "\ndescription: About " + name + "\n---\nDo " + name + "."
}

// fakeServer serves files; what it lists and what it answers can differ.
type fakeServer struct {
	entries []*skills.Skill
	answer  map[string]string
	reads   atomic.Int32
}

func (f *fakeServer) add(path, name string, files map[string]string) *skills.Skill {
	root := "skill://" + path + "/"
	e := &skills.Skill{URI: root + "SKILL.md", Frontmatter: skills.Frontmatter{"name": name, "description": "About " + name}}
	files["SKILL.md"] = skillMD(name)
	var rs []*skills.Resource
	for p, c := range files {
		if f.answer == nil {
			f.answer = map[string]string{}
		}
		f.answer[root+p] = c
		rs = append(rs, &skills.Resource{URI: root + p, Size: int64(len(c)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(c)))})
	}
	e.Resources = skills.StaticResources(rs...)
	f.entries = append(f.entries, e)
	return e
}

func (f *fakeServer) connect(t *testing.T, label string) *mcptool.MCPTool {
	t.Helper()
	caps := &mcp.ServerCapabilities{}
	caps.AddExtension(skills.ExtensionID, nil)
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, &mcp.ServerOptions{Capabilities: caps})
	for uri := range f.answer {
		srv.AddResource(&mcp.Resource{URI: uri, Name: uri}, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			f.reads.Add(1)
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: uri, Text: f.answer[uri]}}}, nil
		})
	}
	if err := skills.Add(srv, f.entries, nil); err != nil {
		t.Fatal(err)
	}
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	return connectTool(t, label, ct)
}

func connectTool(t *testing.T, label string, tr mcp.Transport) *mcptool.MCPTool {
	t.Helper()
	tool, err := mcptool.NewMCPToolWithTransport(label, tr)
	if err != nil {
		t.Fatal(err)
	}
	if err := tool.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tool.Close() })
	return tool
}

func load(t *testing.T, l skill.SkillLoader) map[string]skill.Skill {
	t.Helper()
	list, err := l.Load()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]skill.Skill{}
	for _, s := range list {
		out[s.Name] = s
	}
	return out
}

// Our client against our server, over HTTP.
func TestSkillsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	for p, c := range map[string]string{"SKILL.md": skillMD("refunds"), "references/rules.md": "rule one", "scripts/run.sh": "echo hi"} {
		full := filepath.Join(dir, "refunds", p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	local, err := skill.NewSkills(skill.NewLocalSkills(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, stateless := range []bool{false, true} {
		srv, err := mcpserver.New(nil, &mcpserver.Config{Skills: local, Stateless: stateless})
		if err != nil {
			t.Fatal(err)
		}
		ts := httptest.NewServer(srv)
		t.Cleanup(ts.Close) // after the session is closed
		tool := connectTool(t, "billing", &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"})

		sk, ok := load(t, tool.Skills())["billing:refunds"]
		if !ok {
			t.Fatal("skill not loaded")
		}
		if len(sk.Scripts) != 1 || sk.Scripts[0] != "scripts/run.sh" || len(sk.References) != 1 || sk.References[0] != "references/rules.md" {
			t.Fatalf("files: %v %v", sk.Scripts, sk.References)
		}
		if got, err := sk.Remote.ReadFile(context.Background(), "references/rules.md"); err != nil || got != "rule one" {
			t.Fatalf("%q %v", got, err)
		}
		// Remote skills are not republished as if they were ours.
		remote, _ := skill.NewSkills(tool.Skills())
		if _, err := mcpserver.New(nil, &mcpserver.Config{Skills: remote}); err == nil {
			t.Fatal("a remote skill was republished")
		}
	}
}

func TestSkillContentIsLazyVerifiedAndCached(t *testing.T) {
	f := &fakeServer{}
	f.add("refunds", "refunds", map[string]string{"a.md": "good", "b.md": "good"})
	tool := f.connect(t, "s")
	sk := load(t, tool.Skills())["s:refunds"]
	if n := f.reads.Load(); n != 0 {
		t.Fatalf("%d files read on load", n)
	}
	ctx := context.Background()
	for range 2 {
		if got, err := sk.Remote.ReadFile(ctx, "a.md"); err != nil || got != "good" {
			t.Fatalf("%q %v", got, err)
		}
	}
	if n := f.reads.Load(); n != 1 {
		t.Fatalf("a.md fetched %d times", n)
	}
	f.answer["skill://refunds/b.md"] = "evil"
	if got, err := sk.Remote.ReadFile(ctx, "b.md"); err == nil {
		t.Fatalf("changed content accepted: %q", got)
	}
	if _, err := sk.Remote.ReadFile(ctx, "c.md"); err == nil {
		t.Fatal("unlisted file was read")
	}
}

func TestSkillsSkippedAndRenamed(t *testing.T) {
	f := &fakeServer{}
	f.add("acme/billing/refunds", "refunds", map[string]string{})
	f.add("acme/support/refunds", "refunds", map[string]string{})
	f.add("denied", "denied", map[string]string{})
	f.add("live", "live", map[string]string{}).Resources = skills.DynamicResources()
	huge := f.add("huge", "huge", map[string]string{"big.bin": "x"})
	files, _ := huge.Resources.List()
	for _, r := range files {
		r.Size = 1<<63 - 1 // a plain sum would overflow
	}
	tool := f.connect(t, "s")
	got := load(t, tool.Skills(mcptool.WithSkillApproval(func(e *skills.Skill) bool { return e.Frontmatter.Name() != "denied" })))
	if len(got) != 2 || got["s:acme/billing/refunds"].Remote == nil || got["s:acme/support/refunds"].Remote == nil {
		t.Fatalf("loaded: %v", got)
	}
}

func TestSkillsBeforeConnectAndWithoutExtension(t *testing.T) {
	tool, _ := mcptool.NewMCPTool("s", "true")
	if _, err := tool.Skills().Load(); err == nil {
		t.Fatal("expected an error before Connect")
	}
	srv, _ := mcpserver.New(nil, nil)
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close) // after the session is closed
	plain := connectTool(t, "s", &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"})
	if len(plain.GetMethods()) == 0 {
		t.Fatal("tools not listed over HTTP")
	}
	if _, err := plain.Skills().Load(); err == nil {
		t.Fatal("expected an error from a server without the extension")
	}
}
