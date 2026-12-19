package chatimport

import (
	"encoding/json"
	"sort"
	"strings"
	"time"
)

// Claude.ai's export (Settings, Privacy, Export data) is a zip with
// conversations.json, one entry per chat with its messages in order,
// and memories.json with the memory summary Claude keeps about you.
type claudeConversation struct {
	UUID      string    `json:"uuid"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
	Messages  []struct {
		Sender    string    `json:"sender"`
		Text      string    `json:"text"`
		CreatedAt time.Time `json:"created_at"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"chat_messages"`
}

func parseClaudeAI(data []byte) (Export, error) {
	var convs []claudeConversation
	if err := json.Unmarshal(data, &convs); err != nil {
		return Export{}, err
	}
	var out Export
	for _, c := range convs {
		conv := Conversation{Source: "claude-ai:" + c.UUID, Title: c.Name}
		for _, m := range c.Messages {
			var parts []string
			for _, b := range m.Content {
				if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
					parts = append(parts, b.Text)
				}
			}
			t := strings.TrimSpace(strings.Join(parts, "\n"))
			if t == "" {
				t = strings.TrimSpace(m.Text)
			}
			if t == "" {
				continue
			}
			at := m.CreatedAt
			if at.IsZero() {
				at = c.CreatedAt
			}
			switch {
			case m.Sender == "human":
				conv.Turns = append(conv.Turns, Turn{User: t, At: at})
			case m.Sender == "assistant" && len(conv.Turns) > 0:
				conv.Turns[len(conv.Turns)-1].Assistant = t
			}
		}
		if len(conv.Turns) > 0 {
			out.Conversations = append(out.Conversations, conv)
		}
	}
	sort.SliceStable(out.Conversations, func(i, j int) bool {
		return firstAt(out.Conversations[i]).Before(firstAt(out.Conversations[j]))
	})
	return out, nil
}

// parseClaudeMemories reads memories.json: the summary Claude keeps of
// your chats, and one per project.
func parseClaudeMemories(data []byte) (Export, error) {
	var entries []struct {
		Conversations string            `json:"conversations_memory"`
		Projects      map[string]string `json:"project_memories"`
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return Export{}, err
	}
	var out Export
	for _, e := range entries {
		out.Notes = append(out.Notes, splitNotes(e.Conversations, "import:claude-ai-memory", time.Time{})...)
		ids := make([]string, 0, len(e.Projects))
		for id := range e.Projects {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			out.Notes = append(out.Notes, splitNotes(e.Projects[id], "import:claude-ai-project-memory", time.Time{})...)
		}
	}
	return out, nil
}
