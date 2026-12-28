package tools

import (
	"ai-agent/internal/service"
	"ai-agent/internal/tool"
)

// NewDefaultRegistry 用默认依赖装配全部可被模型调用的工具。
//
// 新增工具时只需要在这里补一行，入口和测试都不用改。
func NewDefaultRegistry(orderSvc *service.OrderService, refundSvc *service.RefundService) (*tool.Registry, error) {
	if orderSvc == nil {
		orderSvc = service.NewOrderService()
	}

	registry := tool.NewRegistry()
	for _, item := range []tool.Tool{
		NewQueryOrderTool(orderSvc),
		NewApplyRefundTool(refundSvc),
		NewConfirmRefundTool(refundSvc),
		NewCancelRefundTool(refundSvc),
	} {
		if err := registry.Register(item); err != nil {
			return nil, err
		}
	}
	return registry, nil
}
