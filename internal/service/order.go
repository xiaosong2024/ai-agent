// Package service 承载工具背后的业务流程和外部数据访问。
//
// 工具层只负责“把模型参数翻译成调用”，真正的规则、状态流转、数据存取都在这里。
// 这样换数据源（内存 Mock 换真实接口）只需改这一层，工具定义和提示词都不用动。
package service

import (
	// fmt 用于构造业务错误信息。
	"fmt"
	// sync 提供读写锁，保护 Mock 订单数据和模拟故障计数器。
	"sync"
)

// Order 是订单查询结果。
// 字段直接作为工具返回值序列化给模型，所以都带 JSON tag。
type Order struct {
	// OrderID 是订单号，业务主键。
	OrderID string `json:"order_id"`
	// Status 是物流/订单状态，例如“已签收”。
	Status string `json:"status"`
	// Product 是商品名称，帮助模型和用户确认是不是同一件东西。
	Product string `json:"product"`
	// Amount 是订单金额，退款校验时用来做上限比较。
	Amount float64 `json:"amount"`
	// AfterSale 是售后状态描述，给人看的文案。
	AfterSale string `json:"after_sale_status"`
	// Refundable 表示当前是否可退，是模型判断该不该走退款流程的直接依据。
	Refundable bool `json:"refundable"`
	// RefundReason 记录已知的退款原因，可能为空，所以标了 omitempty。
	RefundReason string `json:"refund_reason,omitempty"`
}

// OrderService 提供订单查询能力。
//
// 当前使用内存 Mock 数据；后续接入真实订单服务时，只替换实现。
// 额外保留一个“模拟失败次数”开关，是为了测试工具失败重试链路，
// 真实环境里这段逻辑会整块删掉。
type OrderService struct {
	// mu 保护下面两个字段。用读写锁是因为查询远多于修改。
	mu sync.RWMutex
	// failureCount 剩余多少次查询要故意报错，用于演练重试逻辑。
	failureCount int
	// orders 是内存里的订单表，键是订单号。
	orders map[string]Order
}

// NewOrderService 创建默认 Mock 订单服务。
// 预置一条“已签收、可退款”的订单，方便一路把退款流程跑通。
func NewOrderService() *OrderService {
	return &OrderService{
		orders: map[string]Order{
			"S0123": {
				OrderID:    "S0123",
				Status:     "已签收",
				Product:    "无线蓝牙耳机",
				Amount:     399.00,
				AfterSale:  "可申请售后",
				Refundable: true,
				// 预置一个退款原因，模型可以直接用它，不必再追问用户。
				RefundReason: "商品质量问题",
			},
		},
	}
}

// SetFailureCount 设置接下来多少次查询模拟超时。
//
// 这是测试专用开关：把它设成正数后，紧接着的若干次查询会失败，
// 用来观察模型是否会按预期的“修正参数/重试/放弃”路径走。
func (s *OrderService) SetFailureCount(count int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failureCount = count
}

// GetByID 按订单号查询订单。
//
// 先处理模拟失败，再查表。两步分开加锁，避免长时间持有写锁。
func (s *OrderService) GetByID(orderID string) (Order, error) {
	// 空订单号直接拒绝：查表也查不到，报错信息还更清楚。
	if orderID == "" {
		return Order{}, fmt.Errorf("order_id 不能为空")
	}

	// 第一段：用写锁处理模拟失败计数器，因为要自减。
	s.mu.Lock()
	if s.failureCount > 0 {
		s.failureCount--
		// 必须在这里解锁再返回，defer 在这里不适用，因为后面还要再拿一次锁。
		s.mu.Unlock()
		return Order{}, fmt.Errorf("模拟订单服务超时，请稍后重试")
	}
	s.mu.Unlock()

	// 第二段：用读锁查表，允许并发查询。
	s.mu.RLock()
	defer s.mu.RUnlock()
	order, ok := s.orders[orderID]
	// 订单不存在时明确告知，模型据此会说“查不到这个订单”而不是编造状态。
	if !ok {
		return Order{}, fmt.Errorf("未找到订单：%s", orderID)
	}
	return order, nil
}

// ValidateRefundAmount 校验退款金额。
//
// 这是独立的纯函数，不依赖服务状态，方便被退款服务和测试直接复用。
func ValidateRefundAmount(amount, orderAmount float64) error {
	// 金额必须为正。0 元退款在业务上没有意义，负数是明显的参数错误。
	if amount <= 0 {
		return fmt.Errorf("退款金额必须大于 0")
	}
	// 上界比较时加 0.001 的容差，是为了绕开浮点数比较误差：
	// 399.0 和 399.00000000000006 在业务上应该被认成相等。
	if amount > orderAmount+0.001 {
		return fmt.Errorf("退款金额 %.2f 超过订单金额 %.2f", amount, orderAmount)
	}
	return nil
}
