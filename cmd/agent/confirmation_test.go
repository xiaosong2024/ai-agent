package main

import (
	"testing"

	"ai-agent/internal/tool"
)

// TestMessageInputValidation 验证普通文本输入必须包含会话 ID 和文本内容。
func TestMessageInputValidation(t *testing.T) {
	// 正常文本输入应通过协议校验。
	input := tool.NewMessageInput("session-1", "订单号是 S0123")
	if err := input.Validate(); err != nil {
		t.Fatalf("正常文本输入校验失败：%v", err)
	}

	// 空文本不能进入模型，否则会产生无意义请求。
	empty := tool.NewMessageInput("session-1", "   ")
	if err := empty.Validate(); err != tool.ErrEmptyMessage {
		t.Fatalf("空文本应返回 ErrEmptyMessage，实际：%v", err)
	}
}

// TestActionInputValidation 验证按钮动作必须携带申请 ID。
func TestActionInputValidation(t *testing.T) {
	// 正常确认动作应通过校验。
	input := tool.NewActionInput("session-1", "RA1", tool.ActionConfirmRefund, "event-1")
	if err := input.Validate(); err != nil {
		t.Fatalf("正常动作输入校验失败：%v", err)
	}

	// 缺少申请 ID 的按钮事件不能执行退款。
	missingApplication := tool.UserInput{
		Type:      tool.InputTypeAction,
		SessionID: "session-1",
		Action:    tool.ActionConfirmRefund,
	}
	if err := missingApplication.Validate(); err != tool.ErrMissingApplicationID {
		t.Fatalf("缺少申请 ID 应返回 ErrMissingApplicationID，实际：%v", err)
	}
}
