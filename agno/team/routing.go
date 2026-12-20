package team

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/utils"
)

// ErrNoMemberSelected is returned in route mode when the answer of the leader
// does not name a member of the team.
var ErrNoMemberSelected = errors.New("the team leader did not select a member")

// routeRequest asks the leader which member should handle the prompt and returns
// its index and the model that decided. A leader that names no member is asked a
// second time; a team with a single member always uses it.
func (t *Team) routeRequest(ctx context.Context, prompt string) (int, string, error) {
	messages := []models.Message{
		{Role: models.TypeSystemRole, Content: t.buildRoutingPrompt(prompt)},
		{Role: models.TypeUserRole, Content: prompt},
	}
	resp, err := t.model.Invoke(ctx, messages)
	if err != nil {
		return 0, "", err
	}
	if len(t.members) == 1 {
		return 0, resp.Model, nil
	}
	if i, ok := t.selectedMember(resp.Content); ok {
		return i, resp.Model, nil
	}

	messages = append(messages,
		models.Message{Role: models.TypeAssistantRole, Content: resp.Content},
		models.Message{Role: models.TypeUserRole, Content: "That is not a team member. Do not handle the request yourself. " +
			"Reply only with the name of the member that should handle it, exactly as listed."},
	)
	if resp, err = t.model.Invoke(ctx, messages); err != nil {
		return 0, "", err
	}
	if i, ok := t.selectedMember(resp.Content); ok {
		return i, resp.Model, nil
	}
	return 0, "", ErrNoMemberSelected
}

// selectedMember finds the member that the answer of the leader refers to. Models
// may explain their choice and mention other members, so a name counts when it
// opens the answer, when it is the only one mentioned, or when it is the only one
// in the last line, the conclusion. A short answer may give the number of the
// member instead. Any other answer is not a choice.
func (t *Team) selectedMember(answer string) (int, bool) {
	_, answer = utils.ExtractThink(answer)
	words := nameWords(answer)
	mentions := t.mentions(words)
	if len(mentions) == 0 {
		return t.memberByNumber(words)
	}
	if first := mentions[0]; first.at == 0 || first.numbered && first.at == 1 {
		return first.member, true
	}
	if member, ok := onlyMember(mentions); ok {
		return member, true
	}
	lines := strings.Split(strings.TrimSpace(answer), "\n")
	return onlyMember(t.mentions(nameWords(lines[len(lines)-1])))
}

// mention is a member named at a position of a text.
type mention struct {
	member, at int
	numbered   bool // preceded by the number of the member
}

// mentions returns the members named in words. Where several names match, the
// longest one counts; members with equal names are told apart by their number.
func (t *Team) mentions(words []string) []mention {
	var found []mention
	for at := 0; at < len(words); {
		best, size := mention{at: at}, 0
		for i, m := range t.members {
			name := nameWords(m.GetName())
			if len(name) == 0 || len(name) < size || !hasPrefix(words[at:], name) {
				continue
			}
			numbered := at > 0 && words[at-1] == strconv.Itoa(i+1)
			if len(name) > size || numbered {
				best.member, best.numbered, size = i, numbered, len(name)
			}
		}
		if size == 0 {
			at++
			continue
		}
		found = append(found, best)
		at += size
	}
	return found
}

func onlyMember(mentions []mention) (int, bool) {
	if len(mentions) == 0 {
		return 0, false
	}
	for _, m := range mentions {
		if m.member != mentions[0].member {
			return 0, false
		}
	}
	return mentions[0].member, true
}

// memberByNumber accepts a short answer with a single number, like "member 2".
func (t *Team) memberByNumber(words []string) (int, bool) {
	const short = 6
	if len(words) > short {
		return 0, false
	}
	number, found := 0, false
	for _, w := range words {
		if n, err := strconv.Atoi(w); err == nil {
			if found {
				return 0, false
			}
			number, found = n, true
		}
	}
	return number - 1, found && number >= 1 && number <= len(t.members)
}

// nameWords splits a text into lowercase words of letters and digits, so that
// "News_Agent" matches "**news agent**".
func nameWords(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}

func hasPrefix(words, prefix []string) bool {
	return len(words) >= len(prefix) && slices.Equal(words[:len(prefix)], prefix)
}

// memberList describes the members for the leader.
func (t *Team) memberList() string {
	var b strings.Builder
	for i, m := range t.members {
		fmt.Fprintf(&b, "%d. %s - %s", i+1, m.GetName(), m.GetRole())
		if d, ok := m.(interface{ GetDescription() string }); ok && d.GetDescription() != "" {
			fmt.Fprintf(&b, ": %s", d.GetDescription())
		}
		b.WriteByte('\n')
	}
	return b.String()
}
