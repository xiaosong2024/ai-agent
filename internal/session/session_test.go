package session

import (
	"path/filepath"
	"testing"

	"ai-agent/internal/llm"
)

// text 生成一个指向字符串的指针，方便构造 llm.Message。
func text(s string) *string {
	return &s
}

// toolCallMessage 构造一条带工具调用的 assistant 消息。
func toolCallMessage(callID string) llm.Message {
	return llm.Message{
		Role: "assistant",
		ToolCalls: []llm.ToolCall{{
			ID:       callID,
			Type:     "function",
			Function: llm.ToolCallFunction{Name: "queryOrder", Arguments: "{}"},
		}},
	}
}

// toolResultMessage 构造一条工具结果消息。
func toolResultMessage(callID string) llm.Message {
	return llm.Message{
		Role:       "tool",
		Name:       "queryOrder",
		ToolCallID: callID,
		Content:    text(`{"ok":true}`),
	}
}

// TestAppendAndLen 验证追加消息和计数。
func TestAppendAndLen(t *testing.T) {
	sess := New("u-001")
	if sess.Len() != 0 {
		t.Fatalf("新建会话应为空，实际 %d 条", sess.Len())
	}

	sess.Append(llm.Message{Role: "user", Content: text("你好")})
	sess.Append(llm.Message{Role: "assistant", Content: text("你好，有什么可以帮你")})

	if sess.Len() != 2 {
		t.Fatalf("追加两条后应为 2 条，实际 %d 条", sess.Len())
	}
	if sess.UserID != "u-001" {
		t.Fatalf("用户名应为 u-001，实际 %s", sess.UserID)
	}
}

// TestMessagesForModelKeepsToolPair 验证裁剪时不会切出“只有工具结果、没有配对调用”的非法片段。
func TestMessagesForModelKeepsToolPair(t *testing.T) {
	sess := New("u-001")
	sess.Append(
		llm.Message{Role: "user", Content: text("查一下 S0123")}, // 0
		toolCallMessage("call-1"),                              // 1
		toolResultMessage("call-1"),                            // 2
		toolResultMessage("call-2"),                            // 3
		llm.Message{Role: "assistant", Content: text("可以退")},   // 4
		llm.Message{Role: "user", Content: text("那就退吧")},        // 5
		toolCallMessage("call-3"),                              // 6
		toolResultMessage("call-3"),                            // 7
		llm.Message{Role: "assistant", Content: text("已受理")},    // 8
	)

	// max=2 时起点落在下标 7（tool 消息），应向前补齐到下标 6 的 assistant 调用消息。
	result := sess.MessagesForModel(2)
	if len(result) != 3 {
		t.Fatalf("应补齐为 3 条（assistant 调用 + 工具结果 + 最终回答），实际 %d 条", len(result))
	}
	if result[0].Role != "assistant" || len(result[0].ToolCalls) == 0 {
		t.Fatalf("首条应是带 tool_calls 的 assistant，实际 role=%s tool_calls=%d",
			result[0].Role, len(result[0].ToolCalls))
	}
	if result[1].Role != "tool" || result[1].ToolCallID != "call-3" {
		t.Fatalf("第二条应是配对工具结果 call-3，实际 role=%s id=%s", result[1].Role, result[1].ToolCallID)
	}

	// 未超上限时应原样返回全部历史。
	all := sess.MessagesForModel(DefaultMaxMessages)
	if len(all) != 9 {
		t.Fatalf("未超上限应返回 9 条，实际 %d 条", len(all))
	}

	// 返回的是副本，改动不应影响会话内部历史。
	all[0] = llm.Message{Role: "system", Content: text("被改")}
	if sess.Messages[0].Role != "user" {
		t.Fatal("MessagesForModel 应返回副本，外部修改不应影响会话")
	}
}

// TestStoreSaveAndReload 验证按用户名落盘后，重新加载能读回历史。
func TestStoreSaveAndReload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")

	store, err := NewStore(path)
	if err != nil {
		t.Fatalf("初始化存储失败：%v", err)
	}

	sess := store.Get("u-001")
	sess.Append(llm.Message{Role: "user", Content: text("查一下 S0123")})
	if err := store.Save(sess); err != nil {
		t.Fatalf("保存会话失败：%v", err)
	}

	// 重新加载，模拟进程重启。
	reloaded, err := NewStore(path)
	if err != nil {
		t.Fatalf("重新加载失败：%v", err)
	}

	got := reloaded.Get("u-001")
	if got.Len() != 1 {
		t.Fatalf("重启后应恢复 1 条历史，实际 %d 条", got.Len())
	}
	if got.Messages[0].MessageContent() != "查一下 S0123" {
		t.Fatalf("恢复的消息内容不对：%s", got.Messages[0].MessageContent())
	}

	// 另一个用户应该是干净的，历史互不串。
	other := reloaded.Get("u-002")
	if other.Len() != 0 {
		t.Fatalf("新用户不应有历史，实际 %d 条", other.Len())
	}
}
