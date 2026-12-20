package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/skill"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const refundsMD = "---\nname: refunds\ndescription: Process refunds\nallowed-tools: Read\nmetadata:\n  since: \"2026-01-02\"\nreviewed: 2026-01-02\n---\n# Refunds\nSee references/rules.md\n"

// writeSkill creates dir/<name> with the given files.
func writeSkill(t *testing.T, dir, name string, files map[string]string) string {
	t.Helper()
	root := filepath.Join(dir, name)
	for p, c := range files {
		full := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func loadSkills(t *testing.T, dir string) *skill.Skills {
	t.Helper()
	s, err := skill.NewSkills(skill.NewLocalSkills(dir, skill.WithValidation(false)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func connectSkills(t *testing.T, cfg *Config) *mcp.ClientSession {
	t.Helper()
	srv, err := New(component.NewRegistry(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	if err := skills.AddMethods(client); err != nil {
		t.Fatal(err)
	}
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestSkillsOverTransport(t *testing.T) {
	dir := t.TempDir()
	root := writeSkill(t, dir, "refunds", map[string]string{
		"SKILL.md": refundsMD, "references/rules.md": "one", "scripts/my run.py": "print(1)",
		"assets/logo.png": "\x89PNG\xff\xfe", "assets/empty.txt": "", "src/a.ts": "let a = 1",
		".env": "SECRET=1", ".git/config": "x",
	})
	secret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(secret, []byte("secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "link.txt")); err != nil {
		t.Skip("no symlinks")
	}
	writeSkill(t, dir, "inactive", map[string]string{"SKILL.md": "---\nname: inactive\ndescription: d\n---\n"})

	for name, stateless := range map[string]bool{"stateful": false, "stateless": true} {
		t.Run(name, func(t *testing.T) {
			sks := loadSkills(t, dir)
			sks.SetActiveSkills([]string{"refunds"})
			cs := connectSkills(t, &Config{Skills: sks, Stateless: stateless})
			ctx := context.Background()

			var got []*skills.Skill
			for s, err := range skills.List(ctx, cs, nil, nil) {
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, s)
			}
			if len(got) != 1 || got[0].URI != "skill://refunds/SKILL.md" {
				t.Fatalf("list: %+v", got)
			}
			if got[0].Frontmatter["reviewed"] != "2026-01-02" {
				t.Fatalf("date not kept: %v", got[0].Frontmatter)
			}

			// Every listed file is readable and matches its digest.
			files, _ := got[0].Resources.List()
			var uris []string
			for _, f := range files {
				uris = append(uris, f.URI)
				res, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: f.URI})
				if err != nil {
					t.Fatal(err)
				}
				data := res.Contents[0].Blob
				if data == nil {
					data = []byte(res.Contents[0].Text)
				}
				if err := skills.VerifyResource(got[0], f.URI, data); err != nil {
					t.Error(err)
				}
				if strings.HasSuffix(f.URI, ".ts") && res.Contents[0].MIMEType != "text/plain" && !strings.HasPrefix(res.Contents[0].MIMEType, "text/") {
					t.Errorf("a.ts served as %s", res.Contents[0].MIMEType)
				}
			}
			all := strings.Join(uris, " ")
			if len(uris) != 6 || strings.Contains(all, "env") || strings.Contains(all, "git") || strings.Contains(all, "link") {
				t.Fatalf("published files: %v", uris)
			}

			if _, err := skills.Get(ctx, cs, &skills.GetSkillParams{URI: "skill://refunds/SKILL.md"}); err != nil {
				t.Fatal(err)
			}
			if _, err := skills.Get(ctx, cs, &skills.GetSkillParams{URI: "skill://inactive/SKILL.md"}); err == nil {
				t.Fatal("an inactive skill was served")
			}
			if _, err := cs.ReadResource(ctx, &mcp.ReadResourceParams{URI: "skill://refunds/.env"}); err == nil {
				t.Fatal("a hidden file was served")
			}
		})
	}
}

// Content is frozen with its digest: an edit on disk must not break clients.
func TestSkillsServeTheHashedContent(t *testing.T) {
	dir := t.TempDir()
	root := writeSkill(t, dir, "refunds", map[string]string{"SKILL.md": refundsMD})
	cs := connectSkills(t, &Config{Skills: loadSkills(t, dir)})
	if err := os.WriteFile(filepath.Join(root, "SKILL.md"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := cs.ReadResource(context.Background(), &mcp.ReadResourceParams{URI: "skill://refunds/SKILL.md"})
	if err != nil || res.Contents[0].Text != refundsMD {
		t.Fatalf("%v %+v", err, res)
	}
}

func TestSkillsCacheScope(t *testing.T) {
	dir := t.TempDir()
	writeSkill(t, dir, "refunds", map[string]string{"SKILL.md": refundsMD})
	for _, authed := range []bool{false, true} {
		cs := connectSkills(t, &Config{Skills: loadSkills(t, dir), Authenticated: authed, Stateless: true})
		page, err := skills.ListPage(context.Background(), cs, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if private := page.CacheScope == "private"; private != authed {
			t.Errorf("authenticated=%v: cacheScope %q", authed, page.CacheScope)
		}
	}
}

func TestSkillsRefusedAtStartup(t *testing.T) {
	for name, md := range map[string]string{
		"nested metadata": "---\nname: bad\ndescription: d\nmetadata:\n  requires:\n    bins: [gh]\n---\n",
		"other name":      "---\nname: other\ndescription: d\n---\n",
		"no frontmatter":  "hello",
	} {
		dir := t.TempDir()
		writeSkill(t, dir, "bad", map[string]string{"SKILL.md": md})
		_, err := New(nil, &Config{Skills: loadSkills(t, dir)})
		if name == "other name" {
			// The URI follows the frontmatter name, so the folder name is free.
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), "cannot be published") {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

// The skills shipped with the repository must stay publishable.
func TestBuiltinSkillsArePublishable(t *testing.T) {
	if _, err := New(nil, &Config{Skills: loadSkills(t, "../../../skills")}); err != nil {
		t.Fatal(err)
	}
}

func TestWithoutSkillsTheExtensionIsNotDeclared(t *testing.T) {
	cs := connectSkills(t, nil)
	caps := cs.InitializeResult().Capabilities
	if len(caps.Extensions) != 0 || caps.Resources != nil || caps.Logging == nil {
		t.Fatalf("capabilities: %+v", caps)
	}
}

func TestCrossOriginRequests(t *testing.T) {
	srv, err := New(nil, &Config{DisableHostCheck: true, AllowedHosts: []string{"evil.example", "app.example"}, AllowedOrigins: []string{"https://app.example"}})
	if err != nil {
		t.Fatal(err)
	}
	for origin, want := range map[string]bool{"https://evil.example": false, "https://app.example": true, "": true} {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		if origin != "" {
			req.Header.Set("Origin", origin)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
		}
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if allowed := rec.Code != http.StatusForbidden; allowed != want {
			t.Errorf("origin %q: status %d", origin, rec.Code)
		}
	}
	if _, err := New(nil, &Config{AllowedOrigins: []string{"app.example"}}); err == nil {
		t.Error("an origin without a scheme was accepted")
	}
}
