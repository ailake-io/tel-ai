package tel

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ConversationMessage is one user or assistant turn saved for a thread.
type ConversationMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// ConversationStore persists bounded conversation history by thread ID.
type ConversationStore interface {
	Load(threadID string) ([]ConversationMessage, error)
	Save(threadID string, messages []ConversationMessage) error
}

// FileConversationStore stores one private JSON file per conversation thread.
type FileConversationStore struct {
	Dir string
	mu  sync.Mutex
}

func NewFileConversationStore(dir string) (*FileConversationStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("memory directory is required")
	}
	return &FileConversationStore{Dir: dir}, nil
}

func (s *FileConversationStore) Load(threadID string) ([]ConversationMessage, error) {
	path, err := s.path(threadID)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open conversation memory: %w", err)
	}
	defer file.Close()
	var messages []ConversationMessage
	if err := json.NewDecoder(file).Decode(&messages); err != nil {
		return nil, fmt.Errorf("decode conversation memory: %w", err)
	}
	return messages, nil
}

func (s *FileConversationStore) Save(threadID string, messages []ConversationMessage) error {
	path, err := s.path(threadID)
	if err != nil {
		return err
	}
	for _, message := range messages {
		if message.Role != "user" && message.Role != "assistant" {
			return fmt.Errorf("unsupported conversation role %q", message.Role)
		}
	}
	content, err := json.Marshal(messages)
	if err != nil {
		return fmt.Errorf("encode conversation memory: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("create memory directory: %w", err)
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return fmt.Errorf("secure memory directory: %w", err)
	}
	file, err := os.CreateTemp(s.Dir, ".thread-*.tmp")
	if err != nil {
		return fmt.Errorf("create memory snapshot: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return fmt.Errorf("secure memory snapshot: %w", err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return fmt.Errorf("write memory snapshot: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync memory snapshot: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close memory snapshot: %w", err)
	}
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("commit memory snapshot: %w", err)
	}
	return nil
}

func (s *FileConversationStore) path(threadID string) (string, error) {
	if strings.TrimSpace(threadID) == "" {
		return "", errors.New("thread ID is required")
	}
	hash := sha256.Sum256([]byte(threadID))
	return filepath.Join(s.Dir, hex.EncodeToString(hash[:])+".json"), nil
}
