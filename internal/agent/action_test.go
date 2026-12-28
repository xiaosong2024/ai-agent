package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"ai-agent/internal/db"
	"ai-agent/internal/service"
)

func newTestHandler(t *testing.T) (*ActionHandler, *service.RefundService) {
	t.Helper()

	path := filepath.Join(t.TempDir(), "refund_applications.json")
	orderSvc := service.NewOrderService()
	refundSvc := service.NewRefundService(db.NewRefundRepository(path), orderSvc)
	return NewActionHandler(refundSvc), refundSvc
}

func TestParseInputDefaultsToMessage(t *testing.T) {
	input, err := ParseInput(`{"text":"订单号是 S0123"}`)
	if err != nil {
		t.Fatalf("解析文本输入失败：%v", err)
	}
	if input.Type != InputTypeMessage {
		t.Fatalf("未指定类型时应默认为 message，实际：%s", input.Type)
	}
}

func TestParseInputRejectsActionWithoutID(t *testing.T) {
	_, err := ParseInput(`{"type":"action","action":"confirm_refund"}`)
	if err == nil {
		t.Fatal("动作输入缺少 application_id 时应返回错误")
	}
}

func TestParseInputRejectsUnknownType(t *testing.T) {
	_, err := ParseInput(`{"type":"weird"}`)
	if err == nil {
		t.Fatal("未知输入类型应返回错误")
	}
}

func TestActionHandlerConfirmSuccess(t *testing.T) {
	handler, refundSvc := newTestHandler(t)

	app, err := refundSvc.CreateApplication(service.RefundRequest{
		OrderID: "S0123",
		Amount:  50,
		Reason:  "商品质量问题",
	})
	if err != nil {
		t.Fatalf("创建申请失败：%v", err)
	}

	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, app.ApplicationID, nil))
	if err != nil {
		t.Fatalf("处理确认动作失败：%v", err)
	}
	if !result.OK {
		t.Fatalf("确认动作应成功，实际：%+v", result)
	}

	refund, ok := result.Data.(service.RefundResult)
	if !ok {
		t.Fatalf("确认结果应包含退款结果，实际：%T", result.Data)
	}
	if refund.RefundID == "" {
		t.Fatal("退款单号不能为空")
	}
}

func TestActionHandlerConfirmMissingApplicationID(t *testing.T) {
	handler, _ := newTestHandler(t)

	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, "", nil))
	if err != nil {
		t.Fatalf("缺少申请 ID 应返回可读结果而不是 Go error：%v", err)
	}
	if result.OK {
		t.Fatalf("缺少申请 ID 不应执行成功：%+v", result)
	}
	if !strings.Contains(result.Message, "application_id") {
		t.Fatalf("错误信息应说明缺少 application_id，实际：%s", result.Message)
	}
}

func TestActionHandlerConfirmUnknownApplication(t *testing.T) {
	handler, _ := newTestHandler(t)

	result, err := handler.Handle(context.Background(), NewActionInput(ActionConfirmRefund, "RA-NOT-EXISTS", nil))
	if err != nil {
		t.Fatalf("未知申请应返回可读结果而不是 Go error：%v", err)
	}
	if result.OK {
		t.Fatalf("未知申请不应执行成功：%+v", result)
	}
}

func TestActionHandlerRejectsMessageInput(t *testing.T) {
	handler, _ := newTestHandler(t)

	if _, err := handler.Handle(context.Background(), NewMessageInput("订单号 S0123")); err == nil {
		t.Fatal("文本输入不应进入动作处理器")
	}
}
