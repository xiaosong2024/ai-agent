package tools

import (
	// context 给工具执行传一个空上下文。
	"context"
	// encoding/json 解析工具返回的 JSON 内容、序列化测试参数。
	"encoding/json"
	// errors 用 errors.Is 校验哨兵错误。
	"errors"
	// path/filepath 在临时目录里拼退款数据文件路径。
	"path/filepath"
	// testing 提供测试框架。
	"testing"
	// time 把服务时间推到过期之后，验证过期逻辑。
	"time"

	// db 提供退款仓储和状态常量。
	"ai-agent/internal/db"
	// service 提供订单、退款服务与哨兵错误。
	"ai-agent/internal/service"
	// tool 提供工具注册表和执行入口。
	"ai-agent/internal/tool"
)

// newTestRegistry 创建一套使用临时退款存储的测试工具集。
// 知识库检索器传 nil，这些用例只关心订单和退款，不需要向量检索。
func newTestRegistry(t *testing.T) (*tool.Registry, *service.RefundService) {
	// 标记测试辅助函数，失败日志指向调用处。
	t.Helper()

	// 临时文件隔离数据，避免用例之间互相看到对方的退款单。
	path := filepath.Join(t.TempDir(), "refund_applications.json")
	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewRefundRepository(path), orderSvc)

	// 注册默认工具集；第三个参数是知识库检索器，这里不需要。
	registry, err := NewDefaultRegistry(orderSvc, refundSvc, nil)
	if err != nil {
		t.Fatalf("注册工具失败：%v", err)
	}
	return registry, refundSvc
}

// mustJSON 把参数结构体序列化成 json.RawMessage，供工具调用使用。
// 序列化失败直接判测试失败：参数都构造不出来，后面的断言就没有意义。
func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	bytes, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("序列化参数失败：%v", err)
	}
	return bytes
}

// TestQueryOrderTool 验证查订单工具能返回正确数据。
func TestQueryOrderTool(t *testing.T) {
	registry, _ := newTestRegistry(t)

	// 工具名和参数结构体的字段名必须和 Schema 一致，否则模型调不通。
	result, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-1",
		Name:      "queryOrder",
		Arguments: mustJSON(t, QueryOrderParams{OrderID: "S0123"}),
	})
	if err != nil {
		t.Fatalf("查询订单失败：%v", err)
	}

	// 工具返回的是 JSON 字符串，这里按订单结构反序列化后断言具体字段。
	var order service.Order
	if err := json.Unmarshal([]byte(result.Content), &order); err != nil {
		t.Fatalf("解析订单结果失败：%v", err)
	}
	// 金额是 399，用来确认返回的确实是这条订单而不是别的。
	if order.OrderID != "S0123" || order.Amount != 399 {
		t.Fatalf("订单数据不一致：%+v", order)
	}
}

// TestApplyAndConfirmRefund 验证“先申请、再确认”这条主链路，以及重复确认会被挡住。
func TestApplyAndConfirmRefund(t *testing.T) {
	registry, _ := newTestRegistry(t)

	// 第一步：申请退款。金额取满额 399，验证边界也允许。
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
	// 申请阶段不能直接退款，必须标记为“等待确认”，这是资金安全的关键设计。
	if !apply.OK || !apply.RequiresConfirmation {
		t.Fatalf("申请结果应等待确认：%+v", apply)
	}
	// 没有申请 ID 就没法确认，等于流程断掉。
	if apply.ApplicationID == "" {
		t.Fatal("申请 ID 不能为空")
	}

	// 第二步：用第一步拿到的申请 ID 确认退款。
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
	// 退款单号是下游生成的，订单号要能对上原单。
	if refund.RefundID == "" || refund.OrderID != "S0123" {
		t.Fatalf("退款结果不一致：%+v", refund)
	}

	// 重复确认应返回“已执行完成”错误。
	// 这条断言防的是重复退款，属于最不能出错的地方。
	_, err = registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-3",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if !errors.Is(err, service.ErrAlreadyExecuted) {
		t.Fatalf("重复确认应返回 ErrAlreadyExecuted，实际：%v", err)
	}
}

// TestCancelRefund 验证取消退款能把状态改掉，并且取消后不能再确认。
func TestCancelRefund(t *testing.T) {
	registry, _ := newTestRegistry(t)

	// 先申请一笔小额退款。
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

	// 取消。
	cancelled, err := registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-2",
		Name:      "cancelRefund",
		Arguments: mustJSON(t, CancelRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if err != nil {
		t.Fatalf("取消退款失败：%v", err)
	}

	// 取消接口返回的是一个宽松的 map，所以这里用 map 解析再取 status。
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

// TestApplyRefundRejectsUnknownOrder 验证对不存在的订单不能建退款申请。
func TestApplyRefundRejectsUnknownOrder(t *testing.T) {
	registry, _ := newTestRegistry(t)

	// 订单号是编的，服务层应该直接拒绝。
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

// TestApplyRefundRejectsAmountOverOrder 验证退款金额不能超过订单金额。
func TestApplyRefundRejectsAmountOverOrder(t *testing.T) {
	registry, _ := newTestRegistry(t)

	// 订单金额是 399，这里申请 400，必须被拦。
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

// TestApplyRefundRejectsDuplicatePending 验证同一订单已有待确认申请时不能重复申请。
func TestApplyRefundRejectsDuplicatePending(t *testing.T) {
	registry, _ := newTestRegistry(t)
	// 两次调用用完全相同的参数，模拟用户或模型重复提交。
	args := mustJSON(t, ApplyRefundParams{OrderID: "S0123", Amount: 10, Reason: "重复申请"})

	if _, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-1", Name: "applyRefund", Arguments: args}); err != nil {
		t.Fatalf("首次申请失败：%v", err)
	}

	// 第二次应该失败，并且返回的是“已有待处理申请”这个哨兵错误。
	_, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-2", Name: "applyRefund", Arguments: args})
	if !errors.Is(err, service.ErrPendingExists) {
		t.Fatalf("重复申请应返回 ErrPendingExists，实际：%v", err)
	}
}

// TestExpiredApplicationCannotConfirm 验证过期申请不能被确认。
func TestExpiredApplicationCannotConfirm(t *testing.T) {
	registry, refundSvc := newTestRegistry(t)

	// 先建一笔正常的申请。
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
	// 用注入时间代替 sleep，测试既快又不会因为机器慢而偶发失败。
	refundSvc.SetNowForCompatibility(time.Now().Add(2 * db.DefaultRefundTTL))

	// 过期后再确认，必须被拒绝。
	_, err = registry.Execute(context.Background(), tool.ToolCall{
		ID:        "call-2",
		Name:      "confirmRefund",
		Arguments: mustJSON(t, ConfirmRefundParams{ApplicationID: apply.ApplicationID}),
	})
	if !errors.Is(err, service.ErrPendingExpired) {
		t.Fatalf("过期确认应返回 ErrPendingExpired，实际：%v", err)
	}
}

// TestRegistryRejectsUnknownTool 验证注册表会拒绝不存在的工具名。
// 模型偶尔会“编”工具名，这里保证这种情况会返回错误而不是静默失败。
func TestRegistryRejectsUnknownTool(t *testing.T) {
	registry, _ := newTestRegistry(t)

	_, err := registry.Execute(context.Background(), tool.ToolCall{ID: "call-1", Name: "notExists", Arguments: json.RawMessage(`{}`)})
	if err == nil {
		t.Fatal("未知工具应返回错误")
	}
}
