package utils

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/devalexandre/agno-golang/agno/utils/terminal"
	"golang.org/x/term"
)

// MessageType for dynamic messages
type MessageType string

const (
	MessageThinking MessageType = "Thinking"
	MessageToolCall MessageType = "Tool Call"
	MessageResponse MessageType = "Response"
	MessageError    MessageType = "Error"
	MessageDebug    MessageType = "Debug"
	MessageSystem   MessageType = "System"
	MessageWarning  MessageType = "Warning"
	// MessageMember is the answer of a team member, named by AgentName.
	MessageMember MessageType = "Member"
)

// ContentUpdateMsg represents an update to a panel
type ContentUpdateMsg struct {
	PanelName MessageType
	Content   string
	AgentName string // Name of the agent producing this content
	Color     string // Color code for the panel (e.g., "cyan", "green", "yellow", "magenta")
	Replace   bool   // If true, replaces the current panel accumulator instead of appending
	Finalize  bool   // If true, renders the final version of the panel (e.g., include duration)
}

// current is the renderer of the panels. It is replaced, not changed, when the
// markdown mode changes, so a panel being drawn keeps a consistent renderer.
var current atomic.Pointer[terminal.PanelRenderer]

func init() {
	current.Store(terminal.NewRenderer(terminal.GetTerminalWidth(), false))
}

func renderer() *terminal.PanelRenderer { return current.Load() }

// GetRenderer returns the global renderer instance
func GetRenderer() *terminal.PanelRenderer {
	return renderer()
}

// SetMarkdownMode enables or disables markdown rendering
func SetMarkdownMode(enabled bool) {
	current.Store(terminal.NewRenderer(terminal.GetTerminalWidth(), enabled))
}

// useMarkdown switches the markdown mode when it differs.
func useMarkdown(markdown bool) {
	if renderer().Markdown != markdown {
		SetMarkdownMode(markdown)
	}
}

// ThinkingPanel displays a thinking panel and returns nil (for compatibility)
func ThinkingPanel(content string) interface{} {
	panel := renderer().RenderThinking(content)
	printAbove(panel)
	return nil // Return nil for compatibility with old spinner interface
}

func ThinkPanel(content string) interface{} {
	panel := renderer().RenderThink(content, 0)
	printAbove(panel)
	return nil // Return nil for compatibility with old spinner interface
}

func ThinkPanelWithDuration(content string, duration float64) interface{} {
	panel := renderer().RenderThink(content, duration)
	printAbove(panel)
	return nil
}

func MessagePanel(content string) interface{} {
	panel := renderer().RenderMessage(content)
	printAbove(panel)
	return nil
}

// PromptPanel is kept for backward compatibility.
func PromptPanel(content string) interface{} {
	return MessagePanel(content)
}

// ResponsePanel displays a response panel with timing
func ResponsePanel(content string, sp interface{}, start time.Time, markdown bool) {
	duration := time.Since(start).Seconds()

	thinking, final := ExtractThink(content)
	if thinking != "" {
		ThinkPanelWithDuration(thinking, duration)
	}
	content = final

	// Update renderer if markdown setting changed
	useMarkdown(markdown)

	panel := renderer().RenderResponse(content, duration)
	printAbove(panel)
}

// ToolCallPanel displays a tool call panel
func ToolCallPanel(content string) {
	panel := renderer().RenderToolCallSimple(content)
	printAbove(panel)
}

// ToolCallPanelWithArgs displays a tool call panel with structured arguments
func ToolCallPanelWithArgs(toolName string, args interface{}) {
	panel := renderer().RenderToolCall(toolName, args)
	printAbove(panel)
}

// DebugPanel displays a debug panel
func DebugPanel(content string) {
	panel := renderer().RenderDebug(content)
	printAbove(panel)
}

// SkillCallPanel displays a skill call panel with structured arguments
func SkillCallPanel(title, content string) {
	panel := renderer().RenderCustom("🛠", title, content, terminal.InfoColor)
	printAbove(panel)
}

// MemberPanel shows the answer of a team member.
func MemberPanel(name, content string) {
	r := renderer()
	printAbove(r.RenderCustom("🤖", name, r.RenderMarkdown(content), terminal.ThinkingColor))
}

// ErrorPanel displays an error panel
func ErrorPanel(err error) {
	panel := renderer().RenderError(err)
	printAbove(panel)
}

// SuccessPanel displays a success panel
func SuccessPanel(content string) {
	panel := renderer().RenderSuccess(content)
	printAbove(panel)
}

// WarningPanel displays a warning panel
func WarningPanel(content string) {
	panel := renderer().RenderWarning(content)
	printAbove(panel)
}

// InfoPanel displays an info panel
func InfoPanel(content string) {
	panel := renderer().RenderInfo(content)
	printAbove(panel)
}

// ReasoningPanel displays a reasoning panel
func ReasoningPanel(content string) {
	panel := renderer().RenderCustom("💭", "Reasoning...", content, terminal.WarningColor)
	printAbove(panel)
}

// liveRefresh is how often a live panel is redrawn while text arrives.
const liveRefresh = 50 * time.Millisecond

// screen guards the terminal while a live panel draws on it. A panel printed
// meanwhile, such as a tool call, clears the live view, prints above it and
// leaves the view to be drawn again below it.
var screen struct {
	sync.Mutex
	drawn  int  // rows of the live view now on the screen
	redraw bool // the live view was cleared to print above it
}

// printAbove prints a whole panel, above the live view if one is drawn.
func printAbove(panel string) {
	screen.Lock()
	defer screen.Unlock()
	clearLiveView()
	fmt.Println(panel)
}

// clearLiveView removes the live view from the screen. The caller holds screen.
func clearLiveView() {
	if screen.drawn > 0 {
		fmt.Printf("\033[%dA\r\033[J", screen.drawn)
		screen.drawn = 0
		screen.redraw = true
	}
}

// livePanels holds the done channel of each live panel, for ClosePanel.
var livePanels sync.Map

// StartSimplePanel starts a live panel and returns the channel that feeds it.
// End it with ClosePanel, which waits until the last update is on the screen.
//
// While text arrives, the panel shows the last lines that fit on the screen,
// redrawn at most every 50ms; the whole panel is printed once it ends. Without
// a terminal, only the finished panels are printed.
func StartSimplePanel(sp interface{}, start time.Time, markdown bool) chan<- ContentUpdateMsg {
	useMarkdown(markdown)
	ch := make(chan ContentUpdateMsg, 64)
	done := make(chan struct{})
	livePanels.Store((chan<- ContentUpdateMsg)(ch), done)
	go func() {
		defer close(done)
		runLivePanel(ch, sp, start, markdown)
	}()
	return ch
}

// ClosePanel ends a panel started by StartSimplePanel and waits until all of
// it was printed.
func ClosePanel(ch chan<- ContentUpdateMsg) {
	close(ch)
	if done, ok := livePanels.LoadAndDelete(ch); ok {
		<-done.(chan struct{})
	}
}

func runLivePanel(ch <-chan ContentUpdateMsg, sp interface{}, start time.Time, markdown bool) {
	isTTY := term.IsTerminal(int(os.Stdout.Fd()))
	var acc strings.Builder
	var active MessageType
	var lastAgent string
	dirty := false
	ticker := time.NewTicker(liveRefresh)
	defer ticker.Stop()

	render := func(final bool) string {
		r := renderer()
		duration := time.Since(start).Seconds()
		switch active {
		case MessageThinking:
			if final {
				return r.RenderThink(acc.String(), duration)
			}
			return r.RenderThinking(acc.String())
		default:
			return r.RenderResponse(acc.String(), duration)
		}
	}
	drawLive := func() {
		dirty = false
		if !isTTY || active == "" {
			return
		}
		view, rows := fitScreen(render(false))
		screen.Lock()
		defer screen.Unlock()
		clearLiveView()
		screen.redraw = false
		fmt.Print(view)
		screen.drawn = rows
	}
	// finish replaces the live view with the whole panel.
	finish := func() {
		if active == "" {
			return
		}
		panel := strings.TrimRight(render(true), "\n") + "\n"
		screen.Lock()
		clearLiveView()
		screen.redraw = false
		fmt.Print(panel)
		screen.Unlock()
		acc.Reset()
		active, dirty = "", false
	}

	for {
		select {
		case u, ok := <-ch:
			if !ok {
				finish()
				return
			}
			if u.PanelName == MessageMember {
				finish()
				MemberPanel(u.AgentName, u.Content)
				continue
			}
			if u.PanelName != MessageResponse && u.PanelName != MessageThinking {
				finish()
				printPanel(u.PanelName, u.Content, sp, start, markdown)
				continue
			}
			if active != "" && active != u.PanelName {
				finish()
			}
			if u.AgentName != "" && u.AgentName != lastAgent {
				finish()
				printAbove("\n▼ " + formatAgentHeader(u.AgentName, u.Color))
				lastAgent = u.AgentName
			}
			active = u.PanelName
			if u.Replace {
				acc.Reset()
			}
			acc.WriteString(u.Content)
			if u.Finalize {
				finish()
				continue
			}
			dirty = true
		case <-ticker.C:
			screen.Lock()
			redraw := screen.redraw
			screen.Unlock()
			if dirty || redraw {
				drawLive()
			}
		}
	}
}

// fitScreen keeps the last lines of a panel that fit on the screen, counting
// the rows that long lines wrap to. The cursor cannot move above the top of the
// screen, so a taller view could not be cleared on the next redraw.
func fitScreen(panel string) (string, int) {
	width, height := terminal.GetTerminalSize()
	lines := strings.Split(strings.TrimRight(panel, "\n"), "\n")
	rowsOf := func(line string) int {
		w := lipgloss.Width(line)
		if width <= 0 || w <= width {
			return 1
		}
		return (w + width - 1) / width
	}
	limit := max(height-1, 3)
	total, first := 0, len(lines)
	for first > 0 && total+rowsOf(lines[first-1]) <= limit {
		total += rowsOf(lines[first-1])
		first--
	}
	if first == 0 {
		return strings.Join(lines, "\n") + "\n", total
	}
	// Room for the line that says the top is hidden.
	for total+1 > limit && first < len(lines) {
		total -= rowsOf(lines[first])
		first++
	}
	marker := lipgloss.NewStyle().Faint(true).Render(fmt.Sprintf("  ⋮ %d lines above, shown when the answer ends", first))
	return marker + "\n" + strings.Join(lines[first:], "\n") + "\n", total + 1
}

// formatAgentHeader formats the agent name with color for professional display
func formatAgentHeader(agentName string, color string) string {
	colorCode := getColorCode(color)
	resetCode := "\033[0m"
	return fmt.Sprintf("%s🤖 %s%s", colorCode, agentName, resetCode)
}

// getColorCode returns ANSI color code for the specified color
func getColorCode(color string) string {
	switch color {
	case "cyan":
		return "\033[36m"
	case "blue":
		return "\033[34m"
	case "green":
		return "\033[32m"
	case "yellow":
		return "\033[33m"
	case "magenta":
		return "\033[35m"
	case "red":
		return "\033[31m"
	case "white":
		return "\033[37m"
	default:
		return "\033[37m"
	}
}

// printPanel prints a panel based on its type
func printPanel(panelName MessageType, content string, sp interface{}, start time.Time, markdown bool) {
	switch panelName {
	case MessageError:
		ErrorPanel(fmt.Errorf("%s", content))
	case MessageWarning:
		WarningPanel(content)
	case MessageDebug:
		DebugPanel(content)
	case MessageSystem:
		InfoPanel(content)
	case MessageToolCall:
		ToolCallPanel(content)
	case MessageResponse:
		// For streaming, just print the content directly
		fmt.Print(content)
	case MessageThinking:
		ThinkingPanel(content)
	default:
		// Default to info panel
		printAbove(renderer().RenderCustom("ℹ", string(panelName), content, terminal.InfoColor))
	}
}

func ExtractThink(content string) (thinking string, final string) {
	const (
		startTag = "<think>"
		endTag   = "</think>"
	)

	start := strings.Index(content, startTag)
	end := strings.Index(content, endTag)

	// If <think>...</think> block exists
	if start != -1 && end != -1 && end > start {
		thinking := strings.TrimSpace(
			content[start+len(startTag) : end],
		)

		// Remove the <think>...</think> block from final content
		final = strings.TrimSpace(
			content[:start] + content[end+len(endTag):],
		)

		return thinking, final
	}

	// If no <think> tag, return everything as final content
	return "", strings.TrimSpace(content)
}

// Think removes <think>...</think> from content and prints it using ThinkPanel.
// Prefer ExtractThink + ThinkPanelWithDuration when duration is available.
func Think(content string) string {
	thinking, final := ExtractThink(content)
	if thinking != "" {
		ThinkPanel(thinking)
	}
	return final
}
