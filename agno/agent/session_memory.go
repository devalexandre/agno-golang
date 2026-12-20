package agent

import (
	"container/list"
	"context"
	"sync"

	"github.com/devalexandre/agno-golang/agno/compaction"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/storage"
)

// DefaultMaxCachedSessions is how many idle sessions an agent keeps in memory
// when AgentConfig.MaxCachedSessions is zero.
const DefaultMaxCachedSessions = 1000

// conversationTurn is the last exchange of a session.
type conversationTurn struct {
	userMsg      string
	assistantMsg string
}

// sessionMemory is the in-memory state of one conversation. Concurrent runs of
// the same session share it, so every access goes through its methods.
type sessionMemory struct {
	// ioMu serializes loading the session and the read-modify-write cycles on
	// its DB row. Always taken before mu, never while holding it.
	ioMu          sync.Mutex
	metaLoaded    bool
	historyLoaded bool

	mu sync.Mutex
	// foreign marks a session whose stored row belongs to another user: its
	// state is neither loaded from nor written to that row.
	foreign  bool
	messages []models.Message
	appended int // messages ever appended, to find what arrived during a fold
	runs     []*storage.AgentRun
	state    map[string]interface{}
	record   *compaction.Record
	lastTurn conversationTurn
}

// historySnapshot is a consistent copy of a session's replayed history.
type historySnapshot struct {
	messages []models.Message
	record   *compaction.Record
	appended int
}

func (s *sessionMemory) history() historySnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	return historySnapshot{
		messages: append([]models.Message(nil), s.messages...),
		record:   s.record,
		appended: s.appended,
	}
}

// appendMessages adds an exchange atomically and keeps the last max messages
// (0 = no limit).
func (s *sessionMemory) appendMessages(max int, msgs ...models.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.messages = append(s.messages, msgs...)
	s.appended += len(msgs)
	if max > 0 && len(s.messages) > max {
		s.messages = append([]models.Message(nil), s.messages[len(s.messages)-max:]...)
	}
}

// fold replaces the history the fold saw by its kept tail, preserving what
// other runs appended meanwhile.
func (s *sessionMemory) fold(res *compaction.Result, seen historySnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	newer := s.appended - seen.appended
	if newer > len(s.messages) {
		newer = len(s.messages)
	}
	kept := append([]models.Message(nil), res.Kept...)
	s.messages = append(kept, s.messages[len(s.messages)-newer:]...)
	s.record = res.Record
}

func (s *sessionMemory) setHistory(runs []*storage.AgentRun, messages []models.Message, record *compaction.Record) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs, s.messages, s.record = runs, messages, record
	s.appended = len(messages)
}

func (s *sessionMemory) compactionRecord() *compaction.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.record
}

func (s *sessionMemory) addRun(run *storage.AgentRun, limit int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, run)
	if limit > 0 && len(s.runs) > limit {
		s.runs = append([]*storage.AgentRun(nil), s.runs[len(s.runs)-limit:]...)
	}
}

func (s *sessionMemory) runsCopy() []*storage.AgentRun {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*storage.AgentRun(nil), s.runs...)
}

// swapTurn records the latest exchange and returns the one before it.
func (s *sessionMemory) swapTurn(turn conversationTurn) conversationTurn {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.lastTurn
	s.lastTurn = turn
	return prev
}

func (s *sessionMemory) stateCopy() map[string]interface{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]interface{}, len(s.state))
	for k, v := range s.state {
		out[k] = v
	}
	return out
}

func (s *sessionMemory) stateValue(key string) (interface{}, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.state[key]
	return v, ok
}

func (s *sessionMemory) updateState(fn func(map[string]interface{})) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.state)
}

func (s *sessionMemory) isForeign() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.foreign
}

func (s *sessionMemory) markForeign() {
	s.mu.Lock()
	s.foreign = true
	s.mu.Unlock()
}

// sessionKey identifies a conversation. userID is set only for users other
// than the session's owner.
type sessionKey struct{ sessionID, userID string }

type sessionEntry struct {
	key   sessionKey
	owner string // first user seen on the session
	refs  int
	elem  *list.Element // position in the idle list, nil while in use
	mem   *sessionMemory
}

// sessionRegistry holds the sessions of an agent. Idle ones are evicted, least
// recently used first, once there are more than maxIdle.
type sessionRegistry struct {
	mu      sync.Mutex
	maxIdle int
	entries map[sessionKey]*sessionEntry
	idle    *list.List
}

func newSessionRegistry(maxIdle int) *sessionRegistry {
	if maxIdle <= 0 {
		maxIdle = DefaultMaxCachedSessions
	}
	return &sessionRegistry{maxIdle: maxIdle, entries: map[sessionKey]*sessionEntry{}, idle: list.New()}
}

// acquire returns the memory of a session and a function releasing it. The
// first identified user owns the session; another user naming the same session
// ID gets a separate conversation.
func (r *sessionRegistry) acquire(sessionID, userID string) (*sessionMemory, func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.entries[sessionKey{sessionID: sessionID}]
	foreign := false
	if e != nil && userID != "" {
		if e.owner == "" {
			e.owner = userID
		} else if e.owner != userID {
			foreign = true
			e = r.entries[sessionKey{sessionID, userID}]
		}
	}
	if e == nil {
		e = &sessionEntry{
			key:   sessionKey{sessionID: sessionID},
			owner: userID,
			mem:   &sessionMemory{state: map[string]interface{}{}, foreign: foreign},
		}
		if foreign {
			e.key.userID = userID
		}
		r.entries[e.key] = e
	}
	if e.elem != nil {
		r.idle.Remove(e.elem)
		e.elem = nil
	}
	e.refs++
	var once sync.Once
	return e.mem, func() { once.Do(func() { r.release(e) }) }
}

func (r *sessionRegistry) release(e *sessionEntry) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e.refs--
	if e.refs > 0 {
		return
	}
	e.elem = r.idle.PushBack(e)
	for r.idle.Len() > r.maxIdle {
		oldest := r.idle.Remove(r.idle.Front()).(*sessionEntry)
		delete(r.entries, oldest.key)
	}
}

// activeRun is a run in progress.
type activeRun struct {
	agent  *Agent
	cancel context.CancelFunc
}

// agentShared is the state an agent shares with all of its runs.
type agentShared struct {
	// configMu guards the tool list against AddTool / RemoveTool.
	configMu sync.RWMutex

	sessions *sessionRegistry

	runMu      sync.Mutex
	activeRuns map[string]*activeRun

	pausedMu   sync.Mutex
	pausedRuns map[string]*pausedRun
}

func newAgentShared(maxCachedSessions int) *agentShared {
	return &agentShared{
		sessions:   newSessionRegistry(maxCachedSessions),
		activeRuns: map[string]*activeRun{},
		pausedRuns: map[string]*pausedRun{},
	}
}
