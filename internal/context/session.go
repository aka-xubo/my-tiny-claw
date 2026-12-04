// internal/context/session.go
package context

import (
	"slices"
	"sync"
	"time"

	"github.com/aka-xubo/my-tiny-claw/internal/schema"
)

// Session 代表了一次持续的人机交互过程。它负责维护该会话的当前工作历史。
type Session struct {
	ID        string
	WorkDir   string // 该会话绑定的物理工作区
	CreatedAt time.Time
	UpdatedAt time.Time

	runMu sync.Mutex
	// 摘要成功后替换为保留的用户消息和摘要。
	history []schema.Message
	mu      sync.RWMutex // 读写锁，防止并发读写历史时发生 Data Race

	//用于统计该 Session 累计消耗的资源
	TotalPromptTokens     int
	TotalCompletionTokens int
	TotalCostCNY          float64
}

func NewSession(id string, workDir string) *Session {
	return &Session{
		ID:        id,
		WorkDir:   workDir,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		history:   make([]schema.Message, 0),
	}
}

// Append 线程安全地向 Session 中追加消息
func (s *Session) Append(msgs ...schema.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(s.history, msgs...)
	s.UpdatedAt = time.Now()

	// 【持久化预留点】：在真实的工业级实现中（如 Claude Code），
	// 后续会在这里将 s.history 以 JSONL 的格式 Append 到 workDir/.claw/sessions/xxx.jsonl 中。
	// s.SaveToDisk()
}

// Snapshot 返回独立的工作历史，Provider 和压缩器只操作快照。
func (s *Session) Snapshot() []schema.Message {
	s.mu.RLock()
	defer s.mu.RUnlock()
	msgs := slices.Clone(s.history)
	for i, m := range msgs {
		if m.Usage != nil {
			usage := *m.Usage
			msgs[i].Usage = &usage
		}
		msgs[i].ToolCalls = slices.Clone(m.ToolCalls)
		for j, c := range m.ToolCalls {
			msgs[i].ToolCalls[j].Arguments = slices.Clone(c.Arguments)
		}
	}
	return msgs
}

// RecordUsage 是一个给外部 Tracker 调用的辅助方法，用于累加账单
func (s *Session) RecordUsage(prompt int, completion int, cost float64) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.TotalPromptTokens += prompt
	s.TotalCompletionTokens += completion
	s.TotalCostCNY += cost
	return s.TotalCostCNY
}

func (s *Session) LockRun()         { s.runMu.Lock() }
func (s *Session) TryLockRun() bool { return s.runMu.TryLock() }
func (s *Session) UnlockRun()       { s.runMu.Unlock() }

func (s *Session) ReplaceHistory(expectLen int, replacement []schema.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.history = append(append([]schema.Message(nil), replacement...), s.history[expectLen:]...)
	s.UpdatedAt = time.Now()
}

func (s *Session) ContextTokens(system schema.Message, tools []schema.ToolDefinition) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return EstimateTokens(system) + EstimateTools(tools) + estimateHistory(s.history)
}

// ==========================================
// 全局 Session Manager: 用于多用户/多终端隔离
// ==========================================

type SessionManager struct {
	sessions map[string]*Session
	mu       sync.RWMutex
}

var GlobalSessionMgr = &SessionManager{
	sessions: make(map[string]*Session),
}

// GetOrCreate 获取或创建一个会话
func (sm *SessionManager) GetOrCreate(id string, workDir string) *Session {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	if sess, exists := sm.sessions[id]; exists {
		return sess
	}
	sess := NewSession(id, workDir)
	sm.sessions[id] = sess
	return sess
}
