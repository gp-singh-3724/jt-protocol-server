package command

import (
	"context"
	"sync"

	"github.com/gurpreetsingh/jt-protocol-server/pkg/jtid"
)

// MemoryStore keeps a command audit trail in memory.
//
// It backs the local stack and the test suite; Postgres replaces it behind the
// same interface. Commands are retained after completion because the audit
// trail is the point: "who told this truck to reboot, and did it" is a question
// that gets asked days later.
type MemoryStore struct {
	mu    sync.RWMutex
	byID  map[string]Command
	order []string
}

// NewMemoryStore returns an empty store.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{byID: make(map[string]Command)}
}

// Save implements [Store].
func (s *MemoryStore) Save(_ context.Context, cmd *Command) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.byID[cmd.ID]; !exists {
		s.order = append(s.order, cmd.ID)
	}
	// Stored by value so a later mutation of the live command cannot rewrite
	// history that has already been recorded.
	s.byID[cmd.ID] = *cmd
	return nil
}

// Update implements [Store].
func (s *MemoryStore) Update(ctx context.Context, cmd *Command) error {
	return s.Save(ctx, cmd)
}

// Get returns a recorded command.
func (s *MemoryStore) Get(id string) (Command, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cmd, ok := s.byID[id]
	return cmd, ok
}

// Len reports how many commands are recorded.
func (s *MemoryStore) Len() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.byID)
}

// ForDevice returns the recorded commands for one device, oldest first.
func (s *MemoryStore) ForDevice(device jtid.CanonicalID) []Command {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Command
	for _, id := range s.order {
		if cmd := s.byID[id]; cmd.Device == device {
			out = append(out, cmd)
		}
	}
	return out
}

// All returns every recorded command, oldest first.
func (s *MemoryStore) All() []Command {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]Command, 0, len(s.order))
	for _, id := range s.order {
		out = append(out, s.byID[id])
	}
	return out
}
