package tools

import (
	"ai-agent/internal/rag"
	"ai-agent/internal/service"
	"ai-agent/internal/tool"
)

// NewDefaultRegistry 用默认依赖装配全部可被模型调用的工具。
//
// retriever 为空表示知识库未启用（例如没有配置 Embedding 或缓存文件缺失），
// 此时不注册知识检索工具，其余业务工具照常工作。
func NewDefaultRegistry(orderSvc *service.OrderService, refundSvc *service.RefundService, retriever *rag.Retriever) (*tool.Registry, error) {
	if orderSvc == nil {
		orderSvc = service.NewOrderService()
	}

	items := []tool.Tool{
		NewQueryOrderTool(orderSvc),
		NewApplyRefundTool(refundSvc),
		NewConfirmRefundTool(refundSvc),
		NewCancelRefundTool(refundSvc),
	}
	if retriever != nil {
		items = append(items, NewSearchKnowledgeTool(retriever))
	}

	registry := tool.NewRegistry()
	for _, item := range items {
		if err := registry.Register(item); err != nil {
			return nil, err
		}
	}
	return registry, nil
}
