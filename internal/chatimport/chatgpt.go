package chatimport

import (
	"encoding/json"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ChatGPT's export (Settings, Data controls, Export data) is a zip with
// conversations.json: every chat as a tree of messages, since a chat
// branches each time a reply is regenerated or a prompt edited.
type gptConversation struct {
	ID             string             `json:"id"`
	ConversationID string             `json:"conversation_id"`
	Title          string             `json:"title"`
	CreateTime     float64            `json:"create_time"`
	CurrentNode    string             `json:"current_node"`
	Mapping        map[string]gptNode `json:"mapping"`
}

type gptNode struct {
	Parent  string      `json:"parent"`
	Message *gptMessage `json:"message"`
}

type gptMessage struct {
	Author struct {
		Role string `json:"role"`
		Name string `json:"name"`
	} `json:"author"`
	CreateTime float64 `json:"create_time"`
	Recipient  string  `json:"recipient"`
	Content    struct {
		ContentType      string            `json:"content_type"`
		Parts            []json.RawMessage `json:"parts"`
		UserProfile      string            `json:"user_profile"`
		UserInstructions string            `json:"user_instructions"`
		ModelSetContext  string            `json:"model_set_context"`
	} `json:"content"`
	Metadata struct {
		Hidden bool `json:"is_visually_hidden_from_conversation"`
	} `json:"metadata"`
}

func (m *gptMessage) text() string {
	var parts []string
	for _, raw := range m.Content.Parts {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			parts = append(parts, s) // images, files and audio are objects: skipped
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func gptTime(f float64) time.Time {
	if f <= 0 {
		return time.Time{}
	}
	return time.Unix(0, int64(f*1e9))
}

func parseChatGPT(data []byte) (Export, error) {
	var convs []gptConversation
	if err := json.Unmarshal(data, &convs); err != nil {
		return Export{}, err
	}
	var out Export
	var memSnapshot, instr string
	var memAt, instrAt time.Time
	for _, c := range convs {
		id := c.ConversationID
		if id == "" {
			id = c.ID
		}
		conv := Conversation{Source: "chatgpt:" + id, Title: c.Title}
		start := gptTime(c.CreateTime)
		// the branch shown last: walk up from current_node to the root
		var path []*gptMessage
		seen := map[string]bool{}
		for n := c.CurrentNode; n != "" && !seen[n]; n = c.Mapping[n].Parent {
			seen[n] = true
			if m := c.Mapping[n].Message; m != nil {
				path = append(path, m)
			}
		}
		for i := len(path) - 1; i >= 0; i-- {
			m := path[i]
			at := gptTime(m.CreateTime)
			if at.IsZero() {
				at = start
			}
			switch m.Content.ContentType {
			case "user_editable_context": // custom instructions, sent with every chat
				// they change over time: only the latest still holds
				if n := customInstructions(m.Content.UserProfile, m.Content.UserInstructions); n != "" && !at.Before(instrAt) {
					instr, instrAt = n, at
				}
				continue
			case "model_editable_context": // ChatGPT's saved memory as it stood then
				if s := strings.TrimSpace(m.Content.ModelSetContext); s != "" && !at.Before(memAt) {
					memSnapshot, memAt = s, at
				}
				continue
			}
			if m.Metadata.Hidden {
				continue
			}
			role := m.Author.Role
			if role == "assistant" && strings.HasPrefix(m.Recipient, "bio") {
				// "remember that...": the memory tool call itself
				if t := m.text(); t != "" {
					out.Notes = append(out.Notes, Note{Text: t, Source: "import:chatgpt-memory", At: at})
				}
				continue
			}
			if m.Content.ContentType != "text" && m.Content.ContentType != "multimodal_text" {
				continue // code it ran, search results, its reasoning
			}
			t := m.text()
			if t == "" {
				continue
			}
			switch {
			case role == "user":
				conv.Turns = append(conv.Turns, Turn{User: t, At: at})
			case role == "assistant" && (m.Recipient == "" || m.Recipient == "all") && len(conv.Turns) > 0:
				// several messages to one prompt (around tool calls): the
				// last is the answer
				conv.Turns[len(conv.Turns)-1].Assistant = t
			}
		}
		if len(conv.Turns) > 0 {
			out.Conversations = append(out.Conversations, conv)
		}
	}
	if instr != "" {
		out.Notes = append(out.Notes, Note{Text: instr, Source: "import:chatgpt-instructions", At: instrAt})
	}
	if memSnapshot != "" {
		out.Notes = append(out.Notes, splitNotes(memSnapshot, "import:chatgpt-memory", memAt)...)
	}
	sort.SliceStable(out.Conversations, func(i, j int) bool {
		return firstAt(out.Conversations[i]).Before(firstAt(out.Conversations[j]))
	})
	return out, nil
}

func firstAt(c Conversation) time.Time {
	if len(c.Turns) == 0 {
		return time.Time{}
	}
	return c.Turns[0].At
}

func customInstructions(profile, how string) string {
	profile, how = strings.TrimSpace(profile), strings.TrimSpace(how)
	var parts []string
	if profile != "" {
		parts = append(parts, "About me (my ChatGPT custom instructions): "+profile)
	}
	if how != "" {
		parts = append(parts, "How I want answers (my ChatGPT custom instructions): "+how)
	}
	return strings.Join(parts, "\n\n")
}

// memDate is the "[2024-05-01]." ChatGPT puts in front of each saved
// memory in its context.
var memDate = regexp.MustCompile(`^\[(\d{4}-\d{2}-\d{2})\]\.?\s*`)
