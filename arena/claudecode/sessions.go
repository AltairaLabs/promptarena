package claudecode

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/AltairaLabs/PromptKit/runtime/v2/types"
)

// sessionStore remembers which Claude Code session holds each conversation,
// so the next call of that conversation resumes it (--resume) and sends only
// the messages added since. Claude Code then sends the history as separate
// turns, which the prompt cache reads back; rendering the whole history as one
// growing prompt instead wrote all of it to the cache again on every call.
//
// A conversation is identified by everything the model saw: the model, effort,
// system prompt, schema and each message up to and including the reply the
// session gave. A history the engine changed (a guardrail that replaced a
// reply, a rewind) no longer matches, and the call starts a fresh session.
type sessionStore struct {
	mu    sync.Mutex
	byKey map[string]heldSession // conversation key → the session holding it
	ids   map[string]bool        // every session started or continued, for Close
}

// heldSession is a session and the cost Claude Code has reported for it so
// far. A resumed call reports total_cost_usd for the whole session, not for
// itself, so the call's own cost is its total less this.
type heldSession struct {
	id      string
	costUSD float64
}

func newSessionStore() *sessionStore {
	return &sessionStore{byKey: map[string]heldSession{}, ids: map[string]bool{}}
}

// take returns the session that holds the conversation key names and forgets
// it, so two calls that share a history (parallel trials of one scenario) can
// never resume the same session: the second starts its own.
func (s *sessionStore) take(key string) (heldSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, ok := s.byKey[key]
	if ok {
		delete(s.byKey, key)
	}
	return h, ok
}

// put records that session h holds the conversation key names.
func (s *sessionStore) put(key string, h heldSession) {
	if h.id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byKey[key] = h
	s.ids[h.id] = true
}

// track records a session that no conversation continues, so remove deletes its
// transcript too.
func (s *sessionStore) track(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids[id] = true
}

// remove deletes the transcript file of every session this store saw. Claude
// Code keeps one file per session under ~/.claude/projects/<dir>/<id>.jsonl,
// and moves it to the new id when a session is resumed, so one file is left
// per conversation until now.
func (s *sessionStore) remove() {
	s.mu.Lock()
	ids := s.ids
	s.ids, s.byKey = map[string]bool{}, map[string]heldSession{}
	s.mu.Unlock()
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for id := range ids {
		files, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", id+".jsonl"))
		for _, f := range files {
			_ = os.Remove(f)
		}
	}
}

// conversationKey names a conversation by everything the model saw of it.
// Messages are written by role, text and tool-call names and ids, not raw
// arguments, which the engine may re-encode.
func conversationKey(model, effort, system, schema string, msgs []types.Message) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\x00%s\x00%s\x00%s\x00", model, effort, system, schema)
	for i := range msgs {
		m := &msgs[i]
		fmt.Fprintf(&b, "%s\x00%s\x00", m.Role, m.GetContent())
		for _, c := range m.ToolCalls {
			fmt.Fprintf(&b, "call\x00%s\x00%s\x00", c.Name, c.ID)
		}
		if r := m.ToolResult; r != nil {
			fmt.Fprintf(&b, "result\x00%s\x00%s\x00%s\x00%s\x00", r.Name, r.ID, r.Error, r.GetTextContent())
		}
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// roleAssistant is the role of the model's own turns.
const roleAssistant = "assistant"

// continuation renders the messages added since the session's last reply.
func continuation(msgs []types.Message) string {
	return "The conversation continues; the new messages follow, oldest first. Write the assistant's next turn.\n\n" +
		transcriptBody(msgs)
}
