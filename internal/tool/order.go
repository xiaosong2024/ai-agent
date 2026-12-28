// 本文件定义订单领域模型和本地 Mock 订单查询。
//
// 当前没有真实订单数据库，因此查询结果来自内存数据。
// 后续接入订单服务时，只需要替换 QueryOrder 的数据来源，
// 退款申请、确认和执行流程仍可继续使用 Order 结构。
package tool

import (
	"fmt"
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

// queryOrderFailCount 用于本地模拟订单服务超时。
//
// 默认关闭，避免单元测试和退款确认链路被固定失败次数影响；
// 需要复现重试场景时，可在测试或调试入口中调用 SetQueryOrderFailureCount。
var queryOrderFailCount int

// SetQueryOrderFailureCount 设置接下来多少次 QueryOrder 调用模拟超时。
func SetQueryOrderFailureCount(count int) {
	// 该函数只用于测试或本地演示，设置接下来多少次订单查询模拟超时。
	queryOrderFailCount = count
}

// QueryOrder 按订单号查询 Mock 订单。
//
// 目前只内置 S0123；空单号或未知单号返回 error。
// 后续接入真实订单服务时，只需替换函数内部的数据来源，保持入参和返回结构不变。
func QueryOrder(orderID string) (Order, error) {
	// 先校验订单号，避免空字符串进入 Mock 查询。
	if orderID == "" {
		return Order{}, fmt.Errorf("order_id 不能为空")
	}

	// 模拟订单服务超时，让 Agent Loop 把错误回传给模型并触发重试。
	if queryOrderFailCount > 0 {
		queryOrderFailCount--
		DD("模拟 QueryOrder 超时，剩余失败次数", queryOrderFailCount)
		return Order{}, fmt.Errorf("模拟订单服务超时，请稍后重试")
	}

	// Mock 数据查询。当前不查数据库，直接返回写死的演示订单。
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

	// 未知订单返回错误，让上层工具结果回传给模型。
	return Order{}, fmt.Errorf("未找到订单：%s", orderID)
}

// validateRefundAmount 校验退款金额是否为正数且不超过订单金额。
//
// 允许 0.001 元以内的浮点误差，避免 399.00 与 399.0000001 这类计算误差被误判。
func validateRefundAmount(amount, orderAmount float64) error {
	// 退款金额必须大于 0。
	if amount <= 0 {
		return fmt.Errorf("退款金额必须大于 0")
	}

	// 退款金额不能超过订单金额。
	if amount > orderAmount+0.001 {
		return fmt.Errorf("退款金额 %.2f 超过订单金额 %.2f", amount, orderAmount)
	}

	return nil
}

// nowFunc 是当前时间的可替换入口。
//
// 单元测试可以注入固定时间，避免过期判断依赖真实系统时钟。
var nowFunc = time.Now
