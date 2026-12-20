package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"log"
	"mime"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/devalexandre/agno-golang/agno/skill"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v3"
)

const (
	skillFile       = "SKILL.md"
	cacheScopeMine  = "private"
	cacheScopeShare = "public"
)

// publishedSkill is a skill read into memory. The manifest carries the digest of
// every file, so the bytes served must be the ones that were hashed: reading the
// disk again would serve content that clients reject after an edit.
type publishedSkill struct {
	entry *skills.Skill
	files []publishedFile
}

type publishedFile struct {
	uri     string
	path    string
	mime    string
	content []byte
}

// capabilities declares the extensions in use, or returns nil, the SDK default,
// when there is none. Logging is what the SDK declares by default.
func (s *Server) capabilities() *mcp.ServerCapabilities {
	if s.cfg.Skills == nil && !s.cfg.EnableTasks {
		return nil
	}
	caps := &mcp.ServerCapabilities{Logging: &mcp.LoggingCapabilities{}}
	if s.cfg.Skills != nil {
		caps.AddExtension(skills.ExtensionID, nil)
	}
	if s.cfg.EnableTasks {
		caps.AddExtension(TasksExtension, nil)
	}
	return caps
}

// registerSkills publishes the active skills of Config.Skills.
func (s *Server) registerSkills() error {
	if s.cfg.Skills == nil {
		return nil
	}
	names := append([]string{}, s.cfg.Skills.GetActiveSkills()...)
	sort.Strings(names)

	// Behind authentication, a shared cache must not hand the content to others.
	scope := cacheScopeShare
	if !s.isOpen() || s.cfg.Authorize != nil {
		scope = cacheScopeMine
	}

	var entries []*skills.Skill
	byURI := map[string]*skills.Skill{}
	for _, name := range names {
		sk, ok := s.cfg.Skills.GetSkill(name)
		if !ok {
			return fmt.Errorf("mcp: active skill %q is not loaded", name)
		}
		pub, err := readSkill(sk)
		if err != nil {
			return fmt.Errorf("mcp: skill %q cannot be published: %w", name, err)
		}
		if byURI[pub.entry.URI] != nil {
			continue // the same name listed twice as active
		}
		byURI[pub.entry.URI] = pub.entry
		entries = append(entries, pub.entry)
		for _, f := range pub.files {
			s.addSkillFile(sk, f, scope)
		}
	}

	cache := mcp.Cacheable{CacheScope: scope}
	return skills.AddHandlers(s.mcp, &skills.Handlers{
		List: func(context.Context, *skills.ListSkillsRequest) (*skills.ListSkillsResult, error) {
			return &skills.ListSkillsResult{Skills: entries, Cacheable: cache}, nil
		},
		Get: func(_ context.Context, req *skills.GetSkillRequest) (*skills.GetSkillResult, error) {
			return &skills.GetSkillResult{Skill: byURI[req.Params.URI], Cacheable: cache}, nil
		},
	}, nil)
}

func (s *Server) addSkillFile(sk *skill.Skill, f publishedFile, scope string) {
	res := &mcp.Resource{URI: f.uri, Name: f.path, MIMEType: f.mime, Size: int64(len(f.content))}
	if f.path == skillFile {
		res.Name, res.Description = sk.Name, sk.Description
	}
	s.mcp.AddResource(res, func(context.Context, *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
		c := &mcp.ResourceContents{URI: f.uri, MIMEType: f.mime}
		if utf8.Valid(f.content) {
			c.Text = string(f.content)
		} else {
			c.Blob = f.content
		}
		return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{c}, Cacheable: mcp.Cacheable{CacheScope: scope}}, nil
	})
}

// readSkill reads a local skill folder and builds its entry.
func readSkill(sk *skill.Skill) (*publishedSkill, error) {
	if sk.Remote != nil {
		return nil, fmt.Errorf("it comes from %s; only local skills can be published", sk.Remote.Origin())
	}
	if sk.SourcePath == "" {
		return nil, fmt.Errorf("it has no folder (SourcePath is empty)")
	}
	files, err := readSkillFiles(sk.SourcePath, skills.BaselineLimits())
	if err != nil {
		return nil, err
	}

	pub := &publishedSkill{entry: &skills.Skill{URI: skillURI(sk.Name, skillFile)}}
	manifest := make([]*skills.Resource, 0, len(files))
	var skillMD []byte
	for _, f := range files {
		f.uri = skillURI(sk.Name, f.path)
		pub.files = append(pub.files, f)
		manifest = append(manifest, &skills.Resource{
			URI: f.uri, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(f.content)), Size: int64(len(f.content)),
		})
		if f.path == skillFile {
			skillMD = f.content
		}
	}
	if skillMD == nil {
		return nil, fmt.Errorf("missing %s", skillFile)
	}
	if pub.entry.Frontmatter, err = skillFrontmatter(skillMD); err != nil {
		return nil, err
	}
	pub.entry.Resources = skills.StaticResources(manifest...)
	// The same check a client runs: an entry that fails it would be refused.
	if err := skills.VerifySkillMD(pub.entry, skillMD); err != nil {
		return nil, err
	}
	return pub, nil
}

// readSkillFiles reads every regular file under dir. Hidden files and folders
// (.env, .git) are left out, and symbolic links are not followed, since they can
// point outside the skill.
func readSkillFiles(dir string, limits skills.Limits) ([]publishedFile, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, err
	}
	var files []publishedFile
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			log.Printf("mcp: skill file %s is not a regular file, not published", p)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		// Check the size first, so a huge file is refused without being read.
		if total += info.Size(); total > limits.MaxTotalSize {
			return fmt.Errorf("files exceed the limit of %d bytes", limits.MaxTotalSize)
		}
		if len(files) >= limits.MaxResourcesPerSkill {
			return fmt.Errorf("it has more than %d files", limits.MaxResourcesPerSkill)
		}
		content, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		files = append(files, publishedFile{path: rel, mime: skillMIME(rel, content), content: content})
		return nil
	})
	return files, err
}

func skillURI(name, file string) string {
	return (&url.URL{Scheme: "skill", Host: name, Path: "/" + file}).String()
}

// skillMIME picks a type from the content first: the extension alone would call a
// TypeScript file a video.
func skillMIME(file string, content []byte) string {
	ext := strings.ToLower(path.Ext(file))
	byExt := mime.TypeByExtension(ext)
	if !utf8.Valid(content) {
		if byExt != "" && !strings.HasPrefix(byExt, "text/") {
			return byExt
		}
		return "application/octet-stream"
	}
	switch {
	case ext == ".md":
		return "text/markdown"
	case strings.HasPrefix(byExt, "text/"), strings.HasPrefix(byExt, "application/json"):
		return byExt
	}
	return "text/plain"
}

// skillFrontmatter parses the YAML frontmatter as the extension requires: every
// field the author wrote, with dates kept as they were spelled.
func skillFrontmatter(content []byte) (skills.Frontmatter, error) {
	text := bytes.ReplaceAll(content, []byte("\r\n"), []byte("\n"))
	body, ok := bytes.CutPrefix(text, []byte("---\n"))
	if !ok {
		return nil, fmt.Errorf("%s must begin with YAML frontmatter", skillFile)
	}
	// The added line break finds a closing delimiter at the end of the file.
	front, _, ok := bytes.Cut(append(bytes.Clone(body), '\n'), []byte("\n---\n"))
	if !ok {
		return nil, fmt.Errorf("%s frontmatter has no closing ---", skillFile)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(front, &doc); err != nil {
		return nil, fmt.Errorf("%s frontmatter: %w", skillFile, err)
	}
	keepTimestamps(&doc)
	var fields map[string]any
	if err := doc.Decode(&fields); err != nil {
		return nil, fmt.Errorf("%s frontmatter: %w", skillFile, err)
	}
	return skills.Frontmatter(fields), nil
}

func keepTimestamps(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!timestamp" {
		n.Tag = "!!str"
	}
	for _, c := range n.Content {
		keepTimestamps(c)
	}
}
