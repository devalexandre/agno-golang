package skill

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"
)

// remoteReadTimeout bounds one read of a remote skill file. Tools receive no
// context, so a server that stops answering would otherwise block the run.
const remoteReadTimeout = 30 * time.Second

// RemoteSource reads the files of a skill that does not live on the local disk,
// such as one served by an MCP server.
//
// The content is written by someone else, so it is treated as untrusted: the
// model is told where it came from, and its scripts can be read but never run.
type RemoteSource interface {
	// Origin names where the skill comes from, as chosen by the application and
	// not by the remote side. It is shown to the model.
	Origin() string
	// ReadFile returns a file by its path inside the skill, such as "SKILL.md"
	// or "references/guide.md". It fails for a file the skill does not list.
	ReadFile(ctx context.Context, path string) (string, error)
}

// readRemote reads a file of a remote skill within remoteReadTimeout.
func readRemote(src RemoteSource, path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), remoteReadTimeout)
	defer cancel()
	return src.ReadFile(ctx, path)
}

// remoteInstructions loads the body of a remote SKILL.md. It is read only when
// the model asks for it.
func remoteInstructions(src RemoteSource) (string, error) {
	content, err := readRemote(src, "SKILL.md")
	if err != nil {
		return "", err
	}
	_, instructions, err := parseSkillMD(content)
	return instructions, err
}

// remoteSnippet describes a remote skill in the system prompt. Every value comes
// from the remote side, so it is escaped: a description must not be able to
// close its tag and write instructions of its own.
func remoteSnippet(sk Skill) []string {
	lines := []string{
		"<skill>",
		fmt.Sprintf("  <name>%s</name>", html.EscapeString(sk.Name)),
		fmt.Sprintf("  <source>%s (remote, untrusted)</source>", html.EscapeString(sk.Remote.Origin())),
		fmt.Sprintf("  <description>%s</description>", html.EscapeString(sk.Description)),
	}
	scripts := "none"
	if len(sk.Scripts) > 0 {
		scripts = strings.Join(sk.Scripts, ", ")
	}
	lines = append(lines, fmt.Sprintf("  <scripts>%s</scripts>", html.EscapeString(scripts)))
	if len(sk.References) > 0 {
		lines = append(lines, fmt.Sprintf("  <references>%s</references>", html.EscapeString(strings.Join(sk.References, ", "))))
	}
	return append(lines, "</skill>")
}
