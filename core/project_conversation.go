package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

const maxProjectConversationRead = 100
const defaultProjectConversationRetention = 10000

// ProjectMessage is a message shared by agents collaborating in one project room.
type ProjectMessage struct {
	ID        uint64    `json:"id"`
	Sender    string    `json:"sender"`
	Recipient string    `json:"recipient,omitempty"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

// ProjectConversationStore is the shared message contract for cooperating agents.
type ProjectConversationStore interface {
	Send(context.Context, string, string, string) (ProjectMessage, error)
	Read(context.Context, string, uint64, uint32) ([]ProjectMessage, error)
}

// InMemoryProjectConversation is a thread-safe room shared by agents in one process.
type InMemoryProjectConversation struct {
	mu          sync.RWMutex
	nextID      uint64
	maxMessages int
	messages    []ProjectMessage
}

func NewInMemoryProjectConversation(maxMessages ...int) *InMemoryProjectConversation {
	limit := defaultProjectConversationRetention
	if len(maxMessages) > 0 && maxMessages[0] > 0 {
		limit = maxMessages[0]
	}
	return &InMemoryProjectConversation{maxMessages: limit}
}

func (room *InMemoryProjectConversation) Send(ctx context.Context, sender, recipient, content string) (ProjectMessage, error) {
	if err := ctx.Err(); err != nil {
		return ProjectMessage{}, err
	}
	if sender == "" || content == "" || len(content) > 64<<10 {
		return ProjectMessage{}, errors.New("project message requires a sender and content up to 64 KiB")
	}
	room.mu.Lock()
	defer room.mu.Unlock()
	room.nextID++
	message := ProjectMessage{ID: room.nextID, Sender: sender, Recipient: recipient, Content: content, CreatedAt: time.Now().UTC()}
	room.messages = append(room.messages, message)
	if len(room.messages) > room.maxMessages {
		room.messages = append([]ProjectMessage(nil), room.messages[len(room.messages)-room.maxMessages:]...)
	}
	return message, nil
}

func (room *InMemoryProjectConversation) Read(ctx context.Context, reader string, afterID uint64, limit uint32) ([]ProjectMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if reader == "" {
		return nil, errors.New("reader agent ID is required")
	}
	if limit == 0 {
		limit = 50
	}
	if limit > maxProjectConversationRead {
		return nil, fmt.Errorf("message limit cannot exceed %d", maxProjectConversationRead)
	}
	room.mu.RLock()
	defer room.mu.RUnlock()
	result := make([]ProjectMessage, 0, limit)
	for _, message := range room.messages {
		if message.ID <= afterID || message.Recipient != "" && message.Recipient != reader && message.Sender != reader {
			continue
		}
		result = append(result, message)
		if len(result) == int(limit) {
			break
		}
	}
	return result, nil
}

// ProjectConversationTools creates send/read tools for one named agent in a shared room.
func ProjectConversationTools(room ProjectConversationStore, agentID string) []Tool {
	return []Tool{
		{
			Name: "send_project_message", Description: "Send a message to another agent or broadcast it to the project room.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"recipient":{"type":"string"},"content":{"type":"string","minLength":1}},"required":["content"],"additionalProperties":false}`),
			Execute: func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
				var arguments struct {
					Recipient string `json:"recipient"`
					Content   string `json:"content"`
				}
				if err := json.Unmarshal(input, &arguments); err != nil {
					return nil, err
				}
				if room == nil {
					return nil, errors.New("project conversation store is required")
				}
				message, err := room.Send(ctx, agentID, arguments.Recipient, arguments.Content)
				if err != nil {
					return nil, err
				}
				return json.Marshal(message)
			},
		},
		{
			Name: "read_project_conversation", Description: "Read recent project-room messages visible to this agent.",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"after_id":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":100}},"additionalProperties":false}`),
			Execute: func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
				var arguments struct {
					AfterID uint64 `json:"after_id"`
					Limit   uint32 `json:"limit"`
				}
				if err := json.Unmarshal(input, &arguments); err != nil {
					return nil, err
				}
				if room == nil {
					return nil, errors.New("project conversation store is required")
				}
				messages, err := room.Read(ctx, agentID, arguments.AfterID, arguments.Limit)
				if err != nil {
					return nil, err
				}
				return json.Marshal(messages)
			},
		},
	}
}
