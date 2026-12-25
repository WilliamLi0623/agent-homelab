package codexsession

import (
	"context"
	"encoding/json"
	"errors"
	"unicode/utf8"
)

const (
	maxHistoryTurns       = 20
	maxHistoryItemsPage   = 100
	maxHistoryItemPages   = 40 // item pages of one read, all turns together
	maxHistoryMessages    = 200
	maxHistoryMessageSize = 32 << 10
	maxHistoryTotalSize   = 512 << 10
)

type HistoryMessage struct {
	ID        string `json:"id"`
	Role      string `json:"role"`
	Text      string `json:"text"`
	Truncated bool   `json:"truncated,omitempty"`
}

type SessionHistory struct {
	Messages  []HistoryMessage `json:"messages"`
	Truncated bool             `json:"truncated"`
}

// historyItem returns the item of a thread/items/list entry. The App Server wraps
// it as {"turnId":...,"item":{...}}; an entry that is the item itself is accepted
// too. It reports false when neither form gives an item with an id and a type.
func historyItem(entry json.RawMessage) (json.RawMessage, bool) {
	var fields struct {
		ID   string          `json:"id"`
		Type string          `json:"type"`
		Item json.RawMessage `json:"item"`
	}
	if json.Unmarshal(entry, &fields) != nil {
		return nil, false
	}
	if fields.Type == "" && len(fields.Item) > 0 {
		entry = fields.Item
		if json.Unmarshal(entry, &fields) != nil {
			return nil, false
		}
	}
	return entry, fields.ID != "" && fields.Type != ""
}

func visibleHistoryItem(raw json.RawMessage) (HistoryMessage, bool) {
	var item struct {
		ID      string `json:"id"`
		Type    string `json:"type"`
		Text    string `json:"text"`
		Phase   string `json:"phase"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &item) != nil || item.ID == "" {
		return HistoryMessage{}, false
	}
	message := HistoryMessage{ID: item.ID}
	switch item.Type {
	case "userMessage":
		message.Role = "user"
		for _, content := range item.Content {
			if content.Type == "text" {
				message.Text += content.Text
			}
		}
	case "agentMessage":
		switch item.Phase {
		case "", "commentary", "partial_answer", "final_answer":
		default:
			return HistoryMessage{}, false
		}
		message.Role = "assistant"
		message.Text = item.Text
	default:
		return HistoryMessage{}, false
	}
	if message.Text == "" {
		return HistoryMessage{}, false
	}
	message.Text, message.Truncated = truncateHistoryText(message.Text, maxHistoryMessageSize)
	return message, true
}

func truncateHistoryText(value string, limit int) (string, bool) {
	if len(value) <= limit {
		return value, false
	}
	end := limit
	for end > 0 && !utf8.RuneStart(value[end]) {
		end--
	}
	return value[:end], true
}

func fitHistoryMessage(message HistoryMessage, limit int) (HistoryMessage, bool) {
	if limit <= 0 {
		return HistoryMessage{}, false
	}
	if len(message.Text) > limit {
		message.Text, message.Truncated = truncateHistoryText(message.Text, limit)
	}
	if message.Text == "" {
		return HistoryMessage{}, false
	}
	return message, true
}

func (m *SessionManager) History(ctx context.Context, threadID string) (SessionHistory, error) {
	if m.Get(threadID) == nil {
		return SessionHistory{}, errors.New("thread is not registered with this local session manager")
	}
	turns, err := m.client.ListTurns(ctx, threadID, maxHistoryTurns, "")
	if err != nil {
		return SessionHistory{}, err
	}
	type turnRecord struct {
		ID string `json:"id"`
	}
	groups := make([][]HistoryMessage, 0, len(turns.Items))
	textBytes := 0
	truncated := turns.NextCursor != ""
	pagesLeft := maxHistoryItemPages
	for _, rawTurn := range turns.Items {
		var turn turnRecord
		if err := json.Unmarshal(rawTurn, &turn); err != nil || turn.ID == "" {
			return SessionHistory{}, errors.New("App Server returned malformed turn history")
		}
		if pagesLeft == 0 {
			truncated = true
			break
		}
		var group []HistoryMessage
		cursor, full := "", false
		for !full {
			page, err := m.client.ListItems(ctx, threadID, turn.ID, maxHistoryItemsPage, cursor)
			if err != nil {
				return SessionHistory{}, err
			}
			pagesLeft--
			known := len(page.Items) == 0
			for _, entry := range page.Items {
				rawItem, ok := historyItem(entry)
				if !ok {
					continue
				}
				known = true
				message, ok := visibleHistoryItem(rawItem)
				if !ok {
					continue
				}
				message, ok = fitHistoryMessage(message, maxHistoryTotalSize-textBytes)
				if !ok {
					full = true
					break
				}
				if message.Truncated {
					truncated = true
				}
				textBytes += len(message.Text)
				group = append(group, message)
				if len(group) >= maxHistoryMessages || textBytes >= maxHistoryTotalSize {
					full = true
					break
				}
			}
			if !known {
				// An unknown form must not look like an empty conversation.
				return SessionHistory{}, errors.New("App Server returned item history in an unknown form")
			}
			if page.NextCursor == "" {
				break
			}
			if page.NextCursor == cursor {
				return SessionHistory{}, errors.New("App Server item list repeated a pagination cursor")
			}
			cursor = page.NextCursor
			full = full || pagesLeft == 0
		}
		for left, right := 0, len(group)-1; left < right; left, right = left+1, right-1 {
			group[left], group[right] = group[right], group[left]
		}
		if len(group) > 0 {
			groups = append(groups, group)
		}
		if full {
			// The rest of this turn was not read. Older turns would hide the gap.
			truncated = true
			break
		}
	}
	messages := make([]HistoryMessage, 0, min(maxHistoryMessages, maxHistoryTurns*2))
	for groupIndex := len(groups) - 1; groupIndex >= 0; groupIndex-- {
		messages = append(messages, groups[groupIndex]...)
	}
	if len(messages) > maxHistoryMessages {
		messages = messages[len(messages)-maxHistoryMessages:]
		truncated = true
	}
	return SessionHistory{Messages: messages, Truncated: truncated}, nil
}
