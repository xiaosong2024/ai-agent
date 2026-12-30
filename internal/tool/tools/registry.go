package tools

import (
	// rag 提供知识库检索器，只有它可用时才会注册检索工具。
	"ai-agent/internal/rag"
	// service 提供订单与退款两个业务服务。
	"ai-agent/internal/service"
	// tool 提供注册表和工具接口。
	"ai-agent/internal/tool"
)

// NewDefaultRegistry 用默认依赖装配全部可被模型调用的工具。
//
// 这是“模型能做什么”的唯一定义处：想给 Agent 增加能力，就在这里加一行注册。
// retriever 为空表示知识库未启用（例如没有配置 Embedding 或缓存文件缺失），
// 此时不注册知识检索工具，其余业务工具照常工作——这是有意的降级设计，
// 知识库依赖外部向量服务，它挂了不该让整个客服系统不可用。
func NewDefaultRegistry(orderSvc *service.OrderService, refundSvc *service.RefundService, retriever *rag.Retriever) (*tool.Registry, error) {
	// 订单服务是必需依赖：没有它就无法查询订单状态。
	// 这里做兜底而不是报错，是为了让“只想试退款工具”的场景也能跑起来。
	if orderSvc == nil {
		orderSvc = service.NewOrderService()
	}

	// 前四个是业务工具，顺序不影响行为，只影响发给模型时的定义顺序。
	// 查询是只读的，退款申请、确认、取消是写操作，越往后风险越高。
	items := []tool.Tool{
		NewQueryOrderTool(orderSvc),
		NewApplyRefundTool(refundSvc),
		NewConfirmRefundTool(refundSvc),
		NewCancelRefundTool(refundSvc),
	}
	// 知识检索是可选工具：检索器可用才注册。
	// 不注册的情况下，模型看不到这个工具，自然不会去调用它。
	if retriever != nil {
		items = append(items, NewSearchKnowledgeTool(retriever))
	}

	// 逐个注册。任何一步失败（比如工具名重复实现为空）都直接返回错误，
	// 因为少一个工具意味着模型的部分能力凭空消失，属于装配错误。
	registry := tool.NewRegistry()
	for _, item := range items {
		if err := registry.Register(item); err != nil {
			return nil, err
		}
	}
	return registry, nil
}
