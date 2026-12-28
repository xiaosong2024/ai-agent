// Package service 承载工具背后的业务流程和外部数据访问。
package service

import (
	"fmt"
	"sync"
)

// Order 是订单查询结果。
type Order struct {
	OrderID      string  `json:"order_id"`
	Status       string  `json:"status"`
	Product      string  `json:"product"`
	Amount       float64 `json:"amount"`
	AfterSale    string  `json:"after_sale_status"`
	Refundable   bool    `json:"refundable"`
	RefundReason string  `json:"refund_reason,omitempty"`
}

// OrderService 提供订单查询能力。
//
// 当前使用内存 Mock 数据；后续接入真实订单服务时，只替换实现。
type OrderService struct {
	mu              sync.RWMutex
	failureCount    int
	orders          map[string]Order
}

// NewOrderService 创建默认 Mock 订单服务。
func NewOrderService() *OrderService {
	return &OrderService{
		orders: map[string]Order{
			"S0123": {
				OrderID:      "S0123",
				Status:       "已签收",
				Product:      "无线蓝牙耳机",
				Amount:       399.00,
				AfterSale:    "可申请售后",
				Refundable:   true,
				RefundReason: "商品质量问题",
			},
		},
	}
}

// SetFailureCount 设置接下来多少次查询模拟超时。
func (s *OrderService) SetFailureCount(count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failureCount = count
}

// GetByID 按订单号查询订单。
func (s *OrderService) GetByID(orderID string) (Order, error) {
	if orderID == "" {
		return Order{}, fmt.Errorf("order_id 不能为空")
	}

	s.mu.Lock()
	if s.failureCount > 0 {
		s.failureCount--
		s.mu.Unlock()
		return Order{}, fmt.Errorf("模拟订单服务超时，请稍后重试")
	}
	s.mu.Unlock()

	s.mu.RLock()
	defer s.mu.RUnlock()
	order, ok := s.orders[orderID]
	if !ok {
		return Order{}, fmt.Errorf("未找到订单：%s", orderID)
	}
	return order, nil
}

// ValidateRefundAmount 校验退款金额。
func ValidateRefundAmount(amount, orderAmount float64) error {
	if amount <= 0 {
		return fmt.Errorf("退款金额必须大于 0")
	}
	if amount > orderAmount+0.001 {
		return fmt.Errorf("退款金额 %.2f 超过订单金额 %.2f", amount, orderAmount)
	}
	return nil
}
