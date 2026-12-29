package tools

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"ai-agent/internal/db"
	"ai-agent/internal/service"
	"ai-agent/internal/tool"
)

// newTestRegistry 创建一套使用临时退款存储的测试工具集。
func newTestRegistry(t *testing.T) (*tool.Registry, *service.RefundService) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "refund_applications.json")
	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewRefundRepository(path), orderSvc)

	registry, err := NewDefaultRegistry(orderSvc, refundSvc, nil)
	if err != nil {
		t.Fatalf("注册工具失败：%v", err)
	}
	return registry, refundSvc
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	bytes, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("序列化参数失败：%v", err)
	}
	return bytes
}

func TestQueryOrderTool(t *testing.T) {
	registry, _ := newTestRegistry(t)

	result, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-1",
		Name:      "queryOrder",
		Arguments: mustJSON(t, QueryOrderParams{OrderID: "S0123"}),
	})
	if err != nil {
		t.Fatalf("查询订单失败：%v", err)
	}

	var order service.Order
	if err := json.Unmarshal([]byte(result.Content), &order); err != nil {
		t.Fatalf("解析订单结果失败：%v", err)
	}
	if order.OrderID != "S0123" || order.Amount != 399 {
		t.Fatalf("订单数据不一致：%+v", order)
	}
}

func TestApplyAndConfirmRefund(t *testing.T) {
	registry, _ := newTestRegistry(t)

	applied, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:   "call-1",
		Name: "applyRefund",
		Arguments: mustJSON(t, ApplyRefundParams{
			OrderID: "S0123",
			Amount:  399,
			Reason:  "商品质量问题",
		}),
	})
	if err != nil {
		t.Fatalf("创建退款申请失败：%v", err)
	}

	var apply ApplyRefundResponse
	if err := json.Unmarshal([]byte(applied.Content), &apply); err != nil {
		t.Fatalf("解析申请结果失败：%v", err)
	}
	if !apply.OK || !apply.RequiresConfirmation {
		t.Fatalf("申请结果应等待确认：%+v", apply)
	}
	if apply.ApplicationID == "" {
		t.Fatal("申请 ID 不能为空")
	}

	confirmed, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-2",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if err != nil {
		t.Fatalf("确认退款失败：%v", err)
	}

	var refund service.RefundResult
	if err := json.Unmarshal([]byte(confirmed.Content), &refund); err != nil {
		t.Fatalf("解析退款结果失败：%v", err)
	}
	if refund.RefundID == "" || refund.OrderID != "S0123" {
		t.Fatalf("退款结果不一致：%+v", refund)
	}

	// 重复确认应返回“已执行完成”错误。
	_, err = registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-3",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if !errors.Is(err, service.ErrAlreadyExecuted) {
		t.Fatalf("重复确认应返回 ErrAlreadyExecuted，实际：%v", err)
	}
}

func TestCancelRefund(t *testing.T) {
	registry, _ := newTestRegistry(t)

	applied, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:   "call-1",
		Name: "applyRefund",
		Arguments: mustJSON(t, ApplyRefundParams{
			OrderID: "S0123",
			Amount:  10,
			Reason:  "不想要了",
		}),
	})
	if err != nil {
		t.Fatalf("创建退款申请失败：%v", err)
	}

	var apply ApplyRefundResponse
	if err := json.Unmarshal([]byte(applied.Content), &apply); err != nil {
		t.Fatalf("解析申请结果失败：%v", err)
	}

	cancelled, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-2",
		Name:      "cancelRefund",
		Arguments: mustJSON(t, CancelRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if err != nil {
		t.Fatalf("取消退款失败：%v", err)
	}

	var payload map[string]any
	if err := json.Unmarshal([]byte(cancelled.Content), &payload); err != nil {
		t.Fatalf("解析取消结果失败：%v", err)
	}
	if payload["status"] != db.RefundStatusCancelled {
		t.Fatalf("取消后状态应为 %s，实际：%v", db.RefundStatusCancelled, payload["status"])
	}

	// 已取消的申请不能再次确认。
	_, err = registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-3",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if !errors.Is(err, service.ErrAlreadyCancelled) {
		t.Fatalf("取消后确认应返回 ErrAlreadyCancelled，实际：%v", err)
	}
}

func TestApplyRefundRejectsUnknownOrder(t *testing.T) {
	registry, _ := newTestRegistry(t)

	_, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:   "call-1",
		Name: "applyRefund",
		Arguments: mustJSON(t, ApplyRefundParams{
			OrderID: "UNKNOWN",
			Amount:  10,
			Reason:  "测试",
		}),
	})
	if err == nil {
		t.Fatal("未知订单不应创建退款申请")
	}
}

func TestApplyRefundRejectsAmountOverOrder(t *testing.T) {
	registry, _ := newTestRegistry(t)

	_, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:   "call-1",
		Name: "applyRefund",
		Arguments: mustJSON(t, ApplyRefundParams{
			OrderID: "S0123",
			Amount:  400,
			Reason:  "超过订单金额",
		}),
	})
	if err == nil {
		t.Fatal("超过订单金额不应创建退款申请")
	}
}

func TestApplyRefundRejectsDuplicatePending(t *testing.T) {
	registry, _ := newTestRegistry(t)
	args := mustJSON(t, ApplyRefundParams{OrderID: "S0123", Amount: 10, Reason: "重复申请"})

	if _, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-1", Name: "applyRefund", Arguments: args}); err != nil {
		t.Fatalf("首次申请失败：%v", err)
	}

	_, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-2", Name: "applyRefund", Arguments: args})
	if !errors.Is(err, service.ErrPendingExists) {
		t.Fatalf("重复申请应返回 ErrPendingExists，实际：%v", err)
	}
}

func TestExpiredApplicationCannotConfirm(t *testing.T) {
	registry, refundSvc := newTestRegistry(t)

	applied, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:   "call-1",
		Name: "applyRefund",
		Arguments: mustJSON(t, ApplyRefundParams{
			OrderID: "S0123",
			Amount:  10,
			Reason:  "过期测试",
		}),
	})
	if err != nil {
		t.Fatalf("创建申请失败：%v", err)
	}

	var apply ApplyRefundResponse
	if err := json.Unmarshal([]byte(applied.Content), &apply); err != nil {
		t.Fatalf("解析申请结果失败：%v", err)
	}

	// 把服务时间推进到申请过期之后。
	refundSvc.SetNowForCompatibility(time.Now().Add(2 * db.DefaultRefundTTL))

	_, err = registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-2",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if !errors.Is(err, service.ErrPendingExpired) {
		t.Fatalf("过期确认应返回 ErrPendingExpired，实际：%v", err)
	}
}

func TestRegistryRejectsUnknownTool(t *testing.T) {
	registry, _ := newTestRegistry(t)

	_, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-1", Name: "notExists", Arguments: json.RawMessage(`{}`)})
	if err == nil {
		t.Fatal("未知工具应返回错误")
	}
}
