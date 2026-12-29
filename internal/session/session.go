// Package session 负责按用户名保存和恢复多轮对话历史。
//
// 当前阶段的目标只有一个：让同一个人下次进来能接着上一段话聊。
// 因此这里只按用户名索引，一个用户名对应一段持续累积的对话；
// 不区分会话 ID，也不做身份核对——用户名由用户在启动时自报，程序直接采信。
package session

import (
	"errors"
	"strings"
	"time"

	"ai-agent/internal/llm"
)

const (
	// DefaultMaxMessages 是送给模型的历史消息条数上限。
	// 超过上限时只保留最近的部分，避免上下文无限增长。
	DefaultMaxMessages = 30
)

var (
	// ErrUserIDRequired 表示没有提供用户名。
	ErrUserIDRequired = errors.New("用户名不能为空")

	// ErrSessionNil 表示传入的会话为空。
	ErrSessionNil = errors.New("会话对象为空")
)

// Session 是一个用户的对话历史。
//
// Messages 直接复用 llm.Message：它已经带完整 JSON tag，
// 既能原样落盘，也能原样发给模型，不需要中间结构转换。
type Session struct {
	UserID    string        `json:"user_id"`
	Messages  []llm.Message `json:"messages"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
}

// New 创建一个空会话。
func New(userID string) *Session {
	now := time.Now()
	return &Session{
		UserID:    userID,
		Messages:  []llm.Message{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// Append 追加一条或多条消息，并刷新最后活跃时间。
func (s *Session) Append(messages ...llm.Message) {
	if s == nil || len(messages) == 0 {
		return
	}
	s.Messages = append(s.Messages, messages...)
	s.UpdatedAt = time.Now()
}

// Len 返回历史消息条数。
func (s *Session) Len() int {
	if s == nil {
		return 0
	}
	return len(s.Messages)
}

// MessagesForModel 返回送给模型的对话历史视图。
//
// 超过上限时只保留最近的部分。这里有一个必须处理的细节：
// 如果保留范围的起点落在一组工具结果中间，只截断会让历史里出现
// “只有 tool 结果、没有配对 tool_calls”的非法片段，模型接口会直接拒绝。
// 所以起点落在 tool 消息上时，会继续向前补齐到它所属的 assistant 消息。
func (s *Session) MessagesForModel(max int) []llm.Message {
	if s == nil {
		return nil
	}
	if max <= 0 {
		max = DefaultMaxMessages
	}

	messages := s.Messages
	if len(messages) <= max {
		return cloneMessages(messages)
	}

	start := len(messages) - max
	for start > 0 && messages[start].Role == "tool" {
		start--
	}
	return cloneMessages(messages[start:])
}

// cloneMessages 复制切片，避免调用方直接改动会话内部的历史。
func cloneMessages(messages []llm.Message) []llm.Message {
	out := make([]llm.Message, len(messages))
	copy(out, messages)
	return out
}

// NormalizeUserID 去掉用户名两端空白；为空时返回错误。
func NormalizeUserID(raw string) (string, error) {
	userID := strings.TrimSpace(raw)
	if userID == "" {
		return "", ErrUserIDRequired
	}
	return userID, nil
}
