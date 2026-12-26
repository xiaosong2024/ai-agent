package tool

import (
	"errors"
	"testing"
	"time"
)

// TestHandleUserActionRejectsMissingApplicationID 验证按钮动作缺少申请 ID 时，
// 不会生成工具调用，也不会进入退款执行器。
func TestHandleUserActionRejectsMissingApplicationID(t *testing.T) {
	store := newTestRefundStore(t)
	input := NewActionInput("session-1", "", ActionConfirmRefund, "event-1")

	result, err := HandleUserAction(input, store)
	if !errors.Is(err, ErrMissingApplicationID) {
		t.Fatalf("缺少申请 ID 应返回 ErrMissingApplicationID，实际：%v", err)
	}
	if result.AssistantMessage.Role != "" || result.ToolMessage.Role != "" {
		t.Fatalf("协议校验失败时不应生成 assistant/tool 消息，实际：%+v", result)
	}
}

// TestHandleUserActionRejectsMismatchedApplicationID 验证按钮携带的申请 ID
// 与仓储中的申请不一致时，错误会作为 tool 结果回传，而不是执行退款。
func TestHandleUserActionRejectsMismatchedApplicationID(t *testing.T) {
	store := newTestRefundStore(t)
	now := time.Now()
	app := RefundApplication{
		ApplicationID:  "RA-REAL",
		IdempotencyKey: "idem-1",
		Request: RefundRequest{
			OrderID: "S0123",
			Amount:  399,
			Reason:  "商品质量问题",
		},
		ExpiresAt: now.Add(DefaultConfirmationTTL),
	}
	if err := store.CreateApplication(app, now); err != nil {
		t.Fatalf("创建待确认申请失败：%v", err)
	}

	input := NewActionInput("session-1", "RA-WRONG", ActionConfirmRefund, "event-1")
	result, err := HandleUserAction(input, store)
	if err != nil {
		t.Fatalf("申请 ID 不匹配属于工具执行结果，不应返回 Go error：%v", err)
	}
	if result.AssistantMessage.Role != "assistant" {
		t.Fatalf("应生成 assistant 工具调用消息，实际：%+v", result.AssistantMessage)
	}
	if result.ToolMessage.Role != "tool" || result.ToolMessage.ToolCallID == "" {
		t.Fatalf("应生成带 tool_call_id 的工具结果消息，实际：%+v", result.ToolMessage)
	}
	if result.ExecuteResult.Content != "" {
		t.Fatalf("执行失败时不应返回成功执行结果，实际：%+v", result.ExecuteResult)
	}

	pending, err := store.GetApplication("RA-REAL")
	if err != nil {
		t.Fatalf("读取申请失败：%v", err)
	}
	if pending.Status != PendingStatusWaiting {
		t.Fatalf("申请 ID 不匹配时状态应保持 waiting，实际：%s", pending.Status)
	}
}
