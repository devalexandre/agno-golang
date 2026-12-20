package mcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/devalexandre/agno-golang/agno/skill"
	"github.com/modelcontextprotocol/go-sdk/extensions/skills"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	skillFile        = "SKILL.md"
	skillListTimeout = 30 * time.Second
)

// SkillOption configures MCPTool.Skills.
type SkillOption func(*skillLoader)

// WithSkillApproval decides, skill by skill, what may be loaded. The entry lists
// every file with its SHA-256 digest, so an approval can be stored together with
// the content it was given for, and asked again when the content changes.
// Without it, every valid skill of the server is loaded.
func WithSkillApproval(approve func(entry *skills.Skill) bool) SkillOption {
	return func(l *skillLoader) { l.approve = approve }
}

// Skills returns a loader with the skills the server publishes through the MCP
// Skills extension, for AgentConfig.CustomSkillsLoader or skill.NewSkills. Call
// Connect first.
//
// A skill is named "<MCPTool name>:<skill name>", so it never takes the place of
// a local skill or of one from another server. Only the list is fetched on load;
// each file is read when the model asks for it and checked against the digest in
// the list. Scripts can be read but not executed, and allowed-tools is ignored.
//
// Skills that declare dynamic content, which cannot be checked, and skills over
// the limits of the extension (512 files, 16 MiB) are skipped with a warning.
func (m *MCPTool) Skills(opts ...SkillOption) skill.SkillLoader {
	l := &skillLoader{tool: m}
	for _, opt := range opts {
		opt(l)
	}
	return l
}

type skillLoader struct {
	tool    *MCPTool
	approve func(*skills.Skill) bool
}

// Load implements skill.SkillLoader.
func (l *skillLoader) Load() ([]skill.Skill, error) {
	l.tool.mu.RLock()
	session, server, logger := l.tool.session, l.tool.name, l.tool.logger
	l.tool.mu.RUnlock()
	if session == nil {
		return nil, errors.New("MCP skills: call Connect before loading skills")
	}
	ctx, cancel := context.WithTimeout(context.Background(), skillListTimeout)
	defer cancel()

	skip := func(uri string, reason error) {
		logger.Warn("MCP skill skipped", "server", server, "uri", uri, "reason", reason)
	}
	var sources []*mcpSkill
	names := map[string]int{}
	seen := map[string]bool{}
	list := skills.List(ctx, session, nil, &skills.ListOptions{
		SkipInvalidSkills: true,
		OnInvalidSkill:    func(s skills.InvalidSkill) { skip(s.URI, s.Err) },
	})
	for entry, err := range list {
		if err != nil {
			return nil, fmt.Errorf("MCP skills of %s: %w", server, err)
		}
		if seen[entry.URI] {
			continue // repeated on another page
		}
		seen[entry.URI] = true
		src, err := newMCPSkill(server, session, logger, entry)
		if err != nil {
			skip(entry.URI, err)
			continue
		}
		if l.approve != nil && !l.approve(entry) {
			skip(entry.URI, errors.New("not approved"))
			continue
		}
		names[entry.Frontmatter.Name()]++
		sources = append(sources, src)
	}

	out := make([]skill.Skill, 0, len(sources))
	for _, src := range sources {
		name := src.entry.Frontmatter.Name()
		if names[name] > 1 {
			// Two skills of one server may share a name; the path tells them apart.
			name = src.path
		}
		out = append(out, src.skill(server+":"+name))
	}
	return out, nil
}

// mcpSkill reads the files of one skill. It holds the entry it was loaded with:
// only files listed there can be read, and only with the content listed there.
type mcpSkill struct {
	server  string
	session *mcp.ClientSession
	logger  *slog.Logger
	entry   *skills.Skill
	path    string            // skill path in the server, e.g. "acme/billing/refunds"
	order   []string          // file paths, as listed
	uris    map[string]string // file path -> URI

	mu    sync.Mutex
	cache map[string]string // verified content by file path
}

var _ skill.RemoteSource = (*mcpSkill)(nil)

func newMCPSkill(server string, session *mcp.ClientSession, logger *slog.Logger, entry *skills.Skill) (*mcpSkill, error) {
	files, ok := entry.Resources.List()
	if !ok {
		return nil, skills.ErrDynamicResources
	}
	limits := skills.BaselineLimits()
	if len(files) > limits.MaxResourcesPerSkill {
		return nil, fmt.Errorf("it has %d files, the limit is %d", len(files), limits.MaxResourcesPerSkill)
	}
	u, err := url.Parse(entry.URI)
	if err != nil {
		return nil, err
	}
	root := strings.TrimSuffix(u.Path, skillFile)
	s := &mcpSkill{
		server: server, session: session, logger: logger, entry: entry,
		path: strings.Trim(u.Host+root, "/"),
		uris: make(map[string]string, len(files)), cache: map[string]string{},
	}
	var left = limits.MaxTotalSize
	for _, f := range files {
		// Compare with what is left: adding up sizes sent by a server can overflow.
		if f.Size > left {
			return nil, fmt.Errorf("its files exceed the limit of %d bytes", limits.MaxTotalSize)
		}
		left -= f.Size
		fu, err := url.Parse(f.URI)
		if err != nil {
			return nil, err
		}
		file := strings.TrimPrefix(fu.Path, root)
		if strings.ContainsFunc(file, unicode.IsControl) {
			return nil, fmt.Errorf("invalid file name %q", file)
		}
		if _, dup := s.uris[file]; dup {
			return nil, fmt.Errorf("file %q is listed twice", file)
		}
		s.uris[file] = f.URI
		s.order = append(s.order, file)
	}
	return s, nil
}

// skill builds the entry shown to the model. Instructions stay empty: they are
// read through Remote when the model loads the skill.
func (s *mcpSkill) skill(name string) skill.Skill {
	fm := s.entry.Frontmatter
	sk := skill.Skill{Name: name, Description: fm.Description(), Remote: s}
	sk.License, _ = fm["license"].(string)
	sk.Compatibility, _ = fm["compatibility"].(string)
	sk.Metadata, _ = fm["metadata"].(map[string]any)
	for _, file := range s.order {
		switch {
		case file == skillFile:
		case strings.HasPrefix(file, "scripts/"):
			sk.Scripts = append(sk.Scripts, file)
		default:
			sk.References = append(sk.References, file)
		}
	}
	return sk
}

// Origin implements skill.RemoteSource.
func (s *mcpSkill) Origin() string { return "MCP server " + s.server }

// ReadFile implements skill.RemoteSource.
func (s *mcpSkill) ReadFile(ctx context.Context, path string) (string, error) {
	uri, ok := s.uris[path]
	if !ok {
		return "", fmt.Errorf("file %q is not listed in the skill", path)
	}
	s.mu.Lock()
	content, ok := s.cache[path]
	s.mu.Unlock()
	if ok {
		return content, nil
	}

	res, err := s.session.ReadResource(ctx, &mcp.ReadResourceParams{URI: uri})
	if err != nil {
		return "", err
	}
	if len(res.Contents) != 1 || res.Contents[0] == nil || res.Contents[0].URI != uri {
		return "", fmt.Errorf("server returned an unexpected answer for %s", uri)
	}
	data := res.Contents[0].Blob
	if data == nil {
		data = []byte(res.Contents[0].Text)
	}
	if path == skillFile {
		err = skills.VerifySkillMD(s.entry, data)
	} else {
		err = skills.VerifyResource(s.entry, uri, data)
	}
	if err != nil {
		s.logger.Warn("MCP skill content refused", "server", s.server, "uri", uri, "reason", err)
		return "", fmt.Errorf("content differs from what the server listed, reload the skills: %w", err)
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("file %q is not text", path)
	}
	content = string(data)
	s.mu.Lock()
	s.cache[path] = content
	s.mu.Unlock()
	return content, nil
}
