package tel

import (
	"context"
	"encoding/json"
	"testing"
)

func TestInMemoryProjectConversationDeliversBroadcastAndDirectMessages(t *testing.T) {
	room := NewInMemoryProjectConversation()
	if _, err := room.Send(context.Background(), "planner", "", "Need implementation status"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.Send(context.Background(), "reviewer", "planner", "Found one edge case"); err != nil {
		t.Fatal(err)
	}
	readerMessages, err := room.Read(context.Background(), "reviewer", 0, 10)
	if err != nil || len(readerMessages) != 2 || readerMessages[0].Sender != "planner" || readerMessages[1].Sender != "reviewer" {
		t.Fatalf("reviewer messages=%+v err=%v", readerMessages, err)
	}
	plannerMessages, err := room.Read(context.Background(), "planner", 0, 10)
	if err != nil || len(plannerMessages) != 2 || plannerMessages[1].Recipient != "planner" {
		t.Fatalf("planner messages=%+v err=%v", plannerMessages, err)
	}
	if _, err := room.Read(context.Background(), "planner", 0, 101); err == nil {
		t.Fatal("expected read limit to be bounded")
	}
}

func TestProjectConversationToolsShareRoom(t *testing.T) {
	room := NewInMemoryProjectConversation()
	tools := ProjectConversationTools(room, "worker-a")
	if len(tools) != 2 {
		t.Fatalf("tool count=%d", len(tools))
	}
	if _, err := tools[0].Execute(context.Background(), json.RawMessage(`{"recipient":"worker-b","content":"I finished the parser"}`)); err != nil {
		t.Fatal(err)
	}
	output, err := ProjectConversationTools(room, "worker-b")[1].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var messages []ProjectMessage
	if err := json.Unmarshal(output, &messages); err != nil || len(messages) != 1 || messages[0].Sender != "worker-a" {
		t.Fatalf("messages=%+v err=%v", messages, err)
	}
}

func TestInMemoryProjectConversationBoundsRetention(t *testing.T) {
	room := NewInMemoryProjectConversation(2)
	for _, text := range []string{"one", "two", "three"} {
		if _, err := room.Send(context.Background(), "agent", "", text); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := room.Read(context.Background(), "agent", 0, 10)
	if err != nil || len(messages) != 2 || messages[0].ID != 2 || messages[1].ID != 3 {
		t.Fatalf("retained messages=%+v err=%v", messages, err)
	}
}
