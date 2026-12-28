// 本文件负责退款申请生成和退款执行。
// 订单查询位于 order.go，申请持久化和状态迁移位于 refund_store.go。
// 这里不直接处理用户按钮、模型工具调用解析或 CLI 交互，保持单一职责。
package tool

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
)

// RefundResult 是退款受理结果。
// Mock 阶段只表示退款申请已受理，不代表真实退款已经到账。
type RefundResult struct {
	RefundID string  `json:"refund_id"` // 退款单号
	OrderID  string  `json:"order_id"`  // 对应的订单号
	Amount   float64 `json:"amount"`    // 受理金额
	Status   string  `json:"status"`    // 处理状态
	Message  string  `json:"message"`   // 给用户看的说明
}

// CreateRefundApplication 校验订单并创建待确认退款申请。
// 它不会执行退款，只负责生成固化参数和申请 ID。
// 真正的退款必须等用户确认后，由 ConfirmAndExecuteRefund 执行。
func CreateRefundApplication(req RefundRequest) (RefundApplication, error) {
	if strings.TrimSpace(req.OrderID) == "" {
		return RefundApplication{}, fmt.Errorf("order_id 不能为空")
	}
	if req.Amount <= 0 {
		return RefundApplication{}, fmt.Errorf("退款金额必须大于 0")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return RefundApplication{}, fmt.Errorf("退款原因不能为空")
	}

	order, err := QueryOrder(req.OrderID)
	if err != nil {
		return RefundApplication{}, err
	}
	if !order.Refundable {
		return RefundApplication{}, fmt.Errorf("订单 %s 当前不可退款：%s", req.OrderID, order.AfterSale)
	}
	if err := validateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundApplication{}, err
	}

	now := nowFunc()
	applicationID, err := newApplicationID()
	if err != nil {
		return RefundApplication{}, fmt.Errorf("生成退款申请 ID 失败：%w", err)
	}

	// 第一版使用申请级幂等键。真实退款渠道还应使用订单号、金额和业务单号做渠道侧幂等，
	// 避免同一笔退款在网络超时后重复扣款。
	idempotencyKey := "idem-" + strings.ToLower(applicationID)

	return RefundApplication{
		ApplicationID:  applicationID,
		IdempotencyKey: idempotencyKey,
		Request:        req,
		Status:         PendingStatusWaiting,
		CreatedAt:      now,
		ExpiresAt:      now.Add(DefaultConfirmationTTL),
		Message:        "退款申请已创建，等待用户明确确认",
	}, nil
}

// ConfirmAndExecuteRefund 使用已确认申请中的固化参数执行 Mock 退款。
// 调用方必须先完成 RefundStore.ConfirmApplication 和幂等判断。
// 本函数不接收模型新一轮生成的订单号、金额或原因，避免确认前后参数被替换。
func ConfirmAndExecuteRefund(app RefundApplication) (RefundResult, error) {
	if app.Status != PendingStatusConfirmed {
		return RefundResult{}, fmt.Errorf("退款申请尚未确认，当前状态：%s", app.Status)
	}

	if app.ExpiresAt.Before(nowFunc()) {
		return RefundResult{}, ErrPendingExpired
	}

	req := app.Request
	if strings.TrimSpace(req.OrderID) == "" {
		return RefundResult{}, fmt.Errorf("申请中的 order_id 为空")
	}
	if req.Amount <= 0 {
		return RefundResult{}, fmt.Errorf("申请中的退款金额无效")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return RefundResult{}, fmt.Errorf("申请中的退款原因为空")
	}

	order, err := QueryOrder(req.OrderID)
	if err != nil {
		return RefundResult{}, err
	}
	if !order.Refundable {
		return RefundResult{}, fmt.Errorf("订单 %s 当前已不可退款：%s", req.OrderID, order.AfterSale)
	}
	if err := validateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundResult{}, err
	}

	refundID, err := newRefundID()
	if err != nil {
		return RefundResult{}, fmt.Errorf("生成退款单号失败：%w", err)
	}

	return RefundResult{
		RefundID: refundID,
		OrderID:  req.OrderID,
		Amount:   req.Amount,
		Status:   "已受理",
		Message:  "退款申请已提交，预计 1-3 个工作日处理",
	}, nil
}

// ApplyRefund 保留旧接口，供早期 Mock 演示使用。
// 新的 Agent 闭环不应直接调用它；退款必须经过创建申请、用户确认和幂等执行。
func ApplyRefund(req RefundRequest) (RefundResult, error) {
	app, err := CreateRefundApplication(req)
	if err != nil {
		return RefundResult{}, err
	}
	app.Status = PendingStatusConfirmed
	return ConfirmAndExecuteRefund(app)
}

// newApplicationID 生成随机申请 ID。
func newApplicationID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RA" + strings.ToUpper(hex.EncodeToString(b)), nil
}

// newRefundID 生成独立的退款受理单号。
// 退款单号不能依赖申请 ID 的长度，否则短申请 ID 会导致切片越界。
func newRefundID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RF" + strings.ToUpper(hex.EncodeToString(b)), nil
}

// PrintJSON 把任意值格式化成缩进 JSON 打到标准输出。
// 序列化失败时只打印错误，不让调试函数影响主流程。
func PrintJSON(data any) {
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Printf("JSON 序列化失败：%v\n", err)
		return
	}
	fmt.Println(string(bytes))
}
