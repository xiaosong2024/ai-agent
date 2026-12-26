// 本文件是第一周 Agent 闭环使用的本地 Mock 售后工具。
// 所有订单和退款结果都来自内存中的模拟数据，不会访问真实订单系统，也不会产生真实退款。
package tool

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Order 表示一次查询返回的订单及售后状态。
type Order struct {
	OrderID      string  `json:"order_id"`                // 订单号
	Status       string  `json:"status"`                  // 物流/履约状态，如「已签收」
	Product      string  `json:"product"`                 // 商品名称
	Amount       float64 `json:"amount"`                  // 订单金额
	AfterSale    string  `json:"after_sale_status"`       // 售后状态文案
	Refundable   bool    `json:"refundable"`              // 当前是否允许退款
	RefundReason string  `json:"refund_reason,omitempty"` // 可选：记录的退款原因
}

// RefundRequest 是申请退款时调用方必须提供的参数。
type RefundRequest struct {
	OrderID string  `json:"order_id"` // 要退款的订单号
	Amount  float64 `json:"amount"`   // 退款金额
	Reason  string  `json:"reason"`   // 退款原因
}

// RefundResult 是退款受理结果（Mock：只表示「已受理」，不是实际到账）。
type RefundResult struct {
	RefundID string  `json:"refund_id"` // 退款单号
	OrderID  string  `json:"order_id"`  // 对应的订单号
	Amount   float64 `json:"amount"`    // 受理金额
	Status   string  `json:"status"`    // 处理状态
	Message  string  `json:"message"`   // 给用户看的说明
}

// QueryOrder 按订单号查询 Mock 订单。
//
// 目前只内置 S0123；空单号或未知单号返回 error。
// 后续接入真实订单服务时，只需替换函数内部的数据来源，保持入参和返回结构不变。
// queryOrderFailCount 用于本地模拟订单服务超时。
// 默认关闭，避免单元测试和退款确认链路被固定失败次数影响；
// 需要复现 Reflexion 时，可在测试或调试入口中调用 SetQueryOrderFailureCount。
var queryOrderFailCount int

// SetQueryOrderFailureCount 设置接下来多少次 QueryOrder 调用模拟超时。
func SetQueryOrderFailureCount(count int) {
	// 该函数只用于测试或本地演示，设置接下来多少次订单查询模拟超时。
	queryOrderFailCount = count
}

func QueryOrder(orderID string) (Order, error) {
	// 第一段：先校验订单号，避免空字符串进入 Mock 查询。
	if orderID == "" {
		return Order{}, fmt.Errorf("order_id 不能为空")
	}

	// 模拟订单服务超时，让 Agent Loop 把错误回传给模型并触发重试。
	if queryOrderFailCount > 0 {
		queryOrderFailCount--
		DD("模拟 QueryOrder 超时，剩余失败次数", queryOrderFailCount)
		return Order{}, fmt.Errorf("模拟订单服务超时，请稍后重试")
	}

	// 第二段：Mock 数据查询。当前不查数据库，直接返回写死的演示订单。
	if orderID == "S0123" {
		return Order{
			OrderID:      "S0123",
			Status:       "已签收",
			Product:      "无线蓝牙耳机",
			Amount:       399.00,
			AfterSale:    "可申请售后",
			Refundable:   true,
			RefundReason: "商品质量问题",
		}, nil
	}

	// 第三段：未知订单返回错误，让上层工具结果回传给模型。
	return Order{}, fmt.Errorf("未找到订单：%s", orderID)
}

// CreateRefundApplication 校验订单并创建待确认退款申请。
//
// 它不会执行退款，只负责生成固化参数和申请 ID。真正的退款必须等用户确认后，
// 由 ConfirmAndExecuteRefund 使用申请中的参数执行。
func CreateRefundApplication(req RefundRequest) (RefundApplication, error) {
	// 先校验申请参数，避免无效请求进入订单查询和退款流程。
	if strings.TrimSpace(req.OrderID) == "" {
		return RefundApplication{}, fmt.Errorf("order_id 不能为空")
	}
	if req.Amount <= 0 {
		return RefundApplication{}, fmt.Errorf("退款金额必须大于 0")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return RefundApplication{}, fmt.Errorf("退款原因不能为空")
	}

	// 查询订单，确认订单存在且当前允许售后。
	order, err := QueryOrder(req.OrderID)
	if err != nil {
		return RefundApplication{}, err
	}
	if !order.Refundable {
		return RefundApplication{}, fmt.Errorf("订单 %s 当前不可退款：%s", req.OrderID, order.AfterSale)
	}

	// 允许极小浮点误差，但退款金额不能超过订单金额。
	if req.Amount > order.Amount+0.001 {
		return RefundApplication{}, fmt.Errorf("退款金额 %.2f 超过订单金额 %.2f", req.Amount, order.Amount)
	}

	// 生成申请 ID 和申请级幂等键。
	now := time.Now()
	applicationID, err := newApplicationID()
	if err != nil {
		return RefundApplication{}, fmt.Errorf("生成退款申请 ID 失败：%w", err)
	}
	// 第一版使用申请级幂等键。真实退款渠道还应使用订单号、金额和业务单号
	// 做渠道侧幂等，避免同一笔退款在网络超时后重复扣款。
	idempotencyKey := "idem-" + strings.ToLower(applicationID)

	// 返回等待确认的申请，不直接执行退款。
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
//
// 调用方必须先完成 RefundStore.ConfirmApplication 和幂等判断。本函数不接收模型新一轮生成的
// 订单号、金额或原因，避免确认前后参数被替换。
func ConfirmAndExecuteRefund(app RefundApplication) (RefundResult, error) {
	// 只有已确认的申请才能进入执行阶段。
	if app.Status != PendingStatusConfirmed {
		return RefundResult{}, fmt.Errorf("退款申请尚未确认，当前状态：%s", app.Status)
	}

	// 执行前再次检查有效期，防止用户在过期后仍触发退款。
	if app.ExpiresAt.Before(time.Now()) {
		return RefundResult{}, ErrPendingExpired
	}

	// 从申请中读取固化参数，不使用模型新一轮生成的参数。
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

	// 第一段：再次查询订单，防止用户确认期间订单状态发生变化。
	order, err := QueryOrder(req.OrderID)
	if err != nil {
		return RefundResult{}, err
	}
	if !order.Refundable {
		return RefundResult{}, fmt.Errorf("订单 %s 当前已不可退款：%s", req.OrderID, order.AfterSale)
	}
	if req.Amount > order.Amount+0.001 {
		return RefundResult{}, fmt.Errorf("退款金额 %.2f 超过当前订单金额 %.2f", req.Amount, order.Amount)
	}

	// 第二段：返回 Mock 受理结果。这里只表示申请已受理，不代表真实退款到账。
	refundID := "RF" + strings.ToUpper(hex.EncodeToString([]byte(app.ApplicationID))[:12])
	return RefundResult{
		RefundID: refundID,
		OrderID:  req.OrderID,
		Amount:   req.Amount,
		Status:   "已受理",
		Message:  "退款申请已提交，预计 1-3 个工作日处理",
	}, nil
}

// ApplyRefund 保留旧接口，供早期 Mock 演示使用。
//
// 新的 Agent 闭环不应直接调用它；退款必须经过创建申请、用户确认和幂等执行。
func ApplyRefund(req RefundRequest) (RefundResult, error) {
	// 旧接口只用于早期演示：先创建申请，再直接标记为已确认并执行。
	// 新 Agent 闭环不应绕过用户确认，应使用 create、confirm、execute 分离的流程。
	app, err := CreateRefundApplication(req)
	if err != nil {
		return RefundResult{}, err
	}
	app.Status = PendingStatusConfirmed
	return ConfirmAndExecuteRefund(app)
}

// newApplicationID 生成随机申请 ID。
func newApplicationID() (string, error) {
	// 生成 8 字节随机数，再编码成十六进制字符串，作为退款申请 ID。
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RA" + strings.ToUpper(hex.EncodeToString(b)), nil
}

// PrintJSON 把任意值格式化成缩进 JSON 打到标准输出，方便在终端查看。
// 序列化失败时只打印错误，不让调试函数影响主流程。
func PrintJSON(data any) {
	// 调试输出使用缩进 JSON；序列化失败时只打印错误，不影响主流程。
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Printf("JSON 序列化失败：%v\n", err)
		return
	}
	fmt.Println(string(bytes))
}
