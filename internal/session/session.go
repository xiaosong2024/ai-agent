// Package session 负责按用户名保存和恢复多轮对话历史。
//
// 当前阶段的目标只有一个：让同一个人下次进来能接着上一段话聊。
// 因此这里只按用户名索引，一个用户名对应一段持续累积的对话；
// 不区分会话 ID，也不做身份核对——用户名由用户在启动时自报，程序直接采信。
package session

import (
	// errors 用来定义可比较的哨兵错误，调用方能用 errors.Is 判断具体原因。
	"errors"
	// strings 负责清理用户名两端的空白字符。
	"strings"
	// time 记录会话创建时间和最后活跃时间。
	"time"

	// llm 提供消息结构。会话历史直接复用模型层的消息类型，避免多一层转换。
	"ai-agent/internal/llm"
)

const (
	// DefaultMaxMessages 是送给模型的历史消息条数上限。
	// 超过上限时只保留最近的部分，避免上下文无限增长，也控制住 token 成本。
	// 注意单位是“条”不是“轮”，一轮问答至少包含 2 条（用户 + 助手）。
	DefaultMaxMessages = 30
)

var (
	// ErrUserIDRequired 表示没有提供用户名。
	// 定义成哨兵错误而不是每次新建，调用方才能用 errors.Is 稳定判断。
	ErrUserIDRequired = errors.New("用户名不能为空")

	// ErrSessionNil 表示传入的会话为空。
	ErrSessionNil = errors.New("会话对象为空")
)

// Session 是一个用户的对话历史。
//
// Messages 直接复用 llm.Message：它已经带完整 JSON tag，
// 既能原样落盘，也能原样发给模型，不需要中间结构转换。
type Session struct {
	// UserID 是会话的归属键，同时也是落盘时的索引，当前等于“会话标识”。
	UserID string `json:"user_id"`
	// Messages 按时间顺序保存全部消息，包括用户、助手、工具结果和工具调用。
	// 引用回填就是扫这个切片完成的，所以工具结果必须完整保留。
	Messages []llm.Message `json:"messages"`
	// CreatedAt 是首次对话时间，创建后不再改动，用于展示和排查。
	CreatedAt time.Time `json:"created_at"`
	// UpdatedAt 是最后一条消息写入的时间，每次 Append 都会刷新。
	UpdatedAt time.Time `json:"updated_at"`
}

// New 创建一个空会话。
//
// 用空切片而不是 nil，是为了让序列化结果是 [] 而不是 null，避免下游拿到 null 后又要判空。
func New(userID string) *Session {
	// 创建时间和活跃时间初始相同，第一次追加之后才会出现差异。
	now := time.Now()
	return &Session{
		UserID:    userID,
		Messages:  []llm.Message{},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

// Append 追加一条或多条消息，并刷新最后活跃时间。
//
// 用变长参数是为了兼顾两种场景：一轮里只追加用户消息，或一次追加“工具调用 + 多条工具结果”。
func (s *Session) Append(messages ...llm.Message) {
	// 空会话或没有消息要加时直接返回，避免无意义的时间刷新。
	if s == nil || len(messages) == 0 {
		return
	}
	// 一次性追加，底层扩容由 Go 的切片机制处理。
	s.Messages = append(s.Messages, messages...)
	// 刷新活跃时间，用于判断会话是否长期未使用。
	s.UpdatedAt = time.Now()
}

// Len 返回历史消息条数。
// 方法在 nil 上也要安全，因为调用方可能在会话还没创建时就问长度。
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
	// nil 会话没有历史可给。
	if s == nil {
		return nil
	}
	// 上限非法（传了 0 或负数）时退回默认值，避免返回空历史让模型失去上下文。
	if max <= 0 {
		max = DefaultMaxMessages
	}

	// 先看总条数，没超上限就全部给出，这一步是绝大多数情况。
	messages := s.Messages
	if len(messages) <= max {
		return cloneMessages(messages)
	}

	// 超上限时从后往前切，起点是先算出“最近 max 条”的起始下标。
	start := len(messages) - max
	// 关键修正：如果起点正好是一条 tool 消息，说明切在了工具调用组的中间，
	// 这样发出去模型会看到“没有对应 tool_calls 的工具结果”，接口会报 400。
	// 因此继续往前退，直到退到 assistant 消息或到达历史开头。
	for start > 0 && messages[start].Role == "tool" {
		start--
	}
	// 返回副本，避免调用方拿到内部切片后误改历史。
	return cloneMessages(messages[start:])
}

// cloneMessages 复制切片，避免调用方直接改动会话内部的历史。
//
// 这里只做浅拷贝：消息结构里的指针字段（比如 Content）仍然共享，
// 但本项目的用法是“只读不改”，浅拷贝已经足够防护。
func cloneMessages(messages []llm.Message) []llm.Message {
	out := make([]llm.Message, len(messages))
	copy(out, messages)
	return out
}

// NormalizeUserID 去掉用户名两端空白；为空时返回错误。
//
// 用户名同时是落盘时的目录键，所以统一在这里规范化，
// 保证“张三丰”和“ 张三丰 ”被认成同一个人，而纯空白直接拒绝。
func NormalizeUserID(raw string) (string, error) {
	userID := strings.TrimSpace(raw)
	if userID == "" {
		return "", ErrUserIDRequired
	}
	return userID, nil
}
