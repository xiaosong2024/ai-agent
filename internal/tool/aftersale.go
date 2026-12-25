// 本文件是第一周 Agent 闭环使用的本地 Mock 售后工具。
// 所有订单和退款结果都来自内存中的模拟数据，不会访问真实订单系统，也不会产生真实退款。
package tool

import (
	"encoding/json"
	"fmt"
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
// queryOrderFailCount 用于本地模拟订单服务第一次调用超时。
// 验证完 Reflexion 后删除这个变量和下面的模拟失败分支。
var queryOrderFailCount int

func QueryOrder(orderID string) (Order, error) {
	// 第一段：先校验订单号，避免空字符串进入 Mock 查询。
	if orderID == "" {
		return Order{}, fmt.Errorf("order_id 不能为空")
	}

	// 模拟第一次工具执行失败，让 Agent Loop 把错误回传给模型并触发重试。
	queryOrderFailCount++
	DD("第几次调用QueryOrder", queryOrderFailCount)
	if queryOrderFailCount <= 20 {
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

// ApplyRefund 提交 Mock 退款申请。
//
// 只做参数校验并返回「已受理」，不会调用支付渠道、也不会改订单状态。
// 真实实现中这里必须增加权限校验、幂等控制、订单状态检查和退款渠道调用。
func ApplyRefund(req RefundRequest) (RefundResult, error) {
	// 第一段：校验退款请求的三个必填字段，避免无效退款进入 Mock 流程。
	if req.OrderID == "" {
		return RefundResult{}, fmt.Errorf("order_id 不能为空")
	}
	if req.Amount <= 0 {
		return RefundResult{}, fmt.Errorf("退款金额必须大于 0")
	}
	if req.Reason == "" {
		return RefundResult{}, fmt.Errorf("退款原因不能为空")
	}

	// 第二段：返回 Mock 受理结果。这里只表示申请已受理，不代表真实退款到账。
	return RefundResult{
		RefundID: "RF20261217001",
		OrderID:  req.OrderID,
		Amount:   req.Amount,
		Status:   "已受理",
		Message:  "退款申请已提交，预计 1-3 个工作日处理",
	}, nil
}

// PrintJSON 把任意值格式化成缩进 JSON 打到标准输出，方便在终端查看。
// 序列化失败时只打印错误，不让调试函数影响主流程。
func PrintJSON(data any) {
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		fmt.Printf("JSON 序列化失败：%v\n", err)
		return
	}
	fmt.Println(string(bytes))
}
