package agent

import (
	// context 给动作调用传一个空的上下文。
	"context"
	// path/filepath 在临时目录里拼退款数据文件路径。
	"path/filepath"
	// strings 校验错误话术里是否包含关键字段名。
	"strings"
	// testing 提供测试框架。
	"testing"

	// db 提供 JSON 版退款仓储。
	"ai-agent/internal/db"
	// service 提供订单和退款服务。
	"ai-agent/internal/service"
)

// newTestHandler 构造一套独立的动作处理器和退款服务。
// 数据文件放在 t.TempDir() 里，测试之间不会互相污染，跑完自动清理。
func newTestHandler(t *testing.T) (*ActionHandler, *service.RefundService) {
	// 标记这是测试辅助函数，出错时日志直接指向调用它的那行。
	t.Helper()

	// 每个用例一个临时文件，避免并行跑测试时互相覆盖。
	path := filepath.Join(t.TempDir(), "refund_applications.json")
	// 订单服务内部是内存数据，退款服务需要它来校验金额。
	orderSvc := service.NewOrderService()
	// 用临时文件建仓储，再包成退款服务。
	refundSvc := service.NewRefundService(db.NewRefundRepository(path), orderSvc)
	return NewActionHandler(refundSvc), refundSvc
}

// TestParseInputDefaultsToMessage 验证不传 type 时默认按普通消息处理。
func TestParseInputDefaultsToMessage(t *testing.T) {
	// 只给 text，不给 type，是最常见的调用方式。
	input, err := ParseInput(`{"text":"订单号是 S0123"}`)
	if err != nil {
		t.Fatalf("解析文本输入失败：%v", err)
	}
	// 默认值缺失会让这条输入走错处理链，所以这里卡死。
	if input.Type != InputTypeMessage {
		t.Fatalf("未指定类型时应默认为 message，实际：%s", input.Type)
	}
}

// TestParseInputRejectsActionWithoutID 验证动作输入缺少 application_id 会被拒绝。
// 没有申请 ID 的动作无法定位目标，放过去就会在业务层变成难以定位的错误。
func TestParseInputRejectsActionWithoutID(t *testing.T) {
	_, err := ParseInput(`{"type":"action","action":"confirm_refund"}`)
	if err == nil {
		t.Fatal("动作输入缺少 application_id 时应返回错误")
	}
}

// TestParseInputRejectsUnknownType 验证未知输入类型被挡住。
func TestParseInputRejectsUnknownType(t *testing.T) {
	_, err := ParseInput(`{"type":"weird"}`)
	if err == nil {
		t.Fatal("未知输入类型应返回错误")
	}
}

// TestActionHandlerConfirmSuccess 验证确认动作能把一笔退款真正执行掉。
func TestActionHandlerConfirmSuccess(t *testing.T) {
	handler, refundSvc := newTestHandler(t)

	// 先创建一笔符合条件的退款申请作为前置数据。
	app, err := refundSvc.CreateApplication(service.RefundRequest{
		OrderID: "S0123",
		Amount:  50,
		Reason:  "商品质量问题",
	})
	if err != nil {
		t.Fatalf("创建申请失败：%v", err)
	}

	// 再模拟用户点“确认退款”。
	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, app.ApplicationID, nil))
	if err != nil {
		t.Fatalf("处理确认动作失败：%v", err)
	}
	// 业务成功时 OK 必须为 true。
	if !result.OK {
		t.Fatalf("确认动作应成功，实际：%+v", result)
	}

	// 确认动作的 Data 应该是一份退款结果，而不是申请单本身。
	refund, ok := result.Data.(service.RefundResult)
	if !ok {
		t.Fatalf("确认结果应包含退款结果，实际：%T", result.Data)
	}
	// 退款单号由下游生成，为空说明执行链路没走通。
	if refund.RefundID == "" {
		t.Fatal("退款单号不能为空")
	}
}

// TestActionHandlerConfirmMissingApplicationID 验证缺少申请 ID 时返回可读结果而非 Go error。
// 这是有意的设计：入参类问题也要给用户一句能看懂的话。
func TestActionHandlerConfirmMissingApplicationID(t *testing.T) {
	handler, _ := newTestHandler(t)

	// 故意传空字符串。
	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, "", nil))
	if err != nil {
		t.Fatalf("缺少申请 ID 应返回可读结果而不是 Go error：%v", err)
	}
	// 不能因为“有返回”就当成功。
	if result.OK {
		t.Fatalf("缺少申请 ID 不应执行成功：%+v", result)
	}
	// 提示里要指明缺的是哪个字段，否则排查很费劲。
	if !strings.Contains(result.Message, "application_id") {
		t.Fatalf("错误信息应说明缺少 application_id，实际：%s", result.Message)
	}
}

// TestActionHandlerConfirmUnknownApplication 验证对不存在的申请执行确认时给出失败结果。
func TestActionHandlerConfirmUnknownApplication(t *testing.T) {
	handler, _ := newTestHandler(t)

	// 用一个格式合法但库里不存在的申请号。
	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, "RA-NOT-EXISTS", nil))
	if err != nil {
		t.Fatalf("未知申请应返回可读结果而不是 Go error：%v", err)
	}
	// “查不到”属于业务失败，OK 必须是 false。
	if result.OK {
		t.Fatalf("未知申请不应执行成功：%+v", result)
	}
}

// TestActionHandlerRejectsMessageInput 验证文本输入不会被误送进动作处理器。
func TestActionHandlerRejectsMessageInput(t *testing.T) {
	handler, _ := newTestHandler(t)

	// 类型不匹配属于调用方错误，所以这里期望返回 error。
	if _, err := handler.Handle(context.Background(), NewMessageInput("订单号 S0123")); err == nil {
		t.Fatal("文本输入不应进入动作处理器")
	}
}
