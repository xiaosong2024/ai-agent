// Package tools 包含 Agent 可调用的具体工具实现。
//
// 每个工具都实现 tool.Tool 接口：声明自己叫什么、参数长什么样、怎么执行。
// 这些文件只做“把模型给的 JSON 参数翻译成业务调用”，不写业务规则本身。
package tools

import (
	// context 让查询能响应超时和取消。
	"context"
	// encoding/json 接收模型生成的原始参数。
	"encoding/json"
	// fmt 用于构造参数校验错误。
	"fmt"
	// strings 用于判断参数是否为空。
	"strings"

	// service 提供订单查询业务。
	"ai-agent/internal/service"
	// tool 提供工具接口与参数解析辅助。
	"ai-agent/internal/tool"
)

// QueryOrderParams 是 queryOrder 工具参数。
// 只暴露一个订单号，避免模型多传无关字段。
type QueryOrderParams struct {
	// OrderID 是要查询的订单号，必填。
	OrderID string `json:"order_id"`
}

// QueryOrderTool 查询订单。
// 它是只读工具：只查状态，不改任何数据，所以不需要确认流程。
type QueryOrderTool struct {
	// orders 是业务层服务，工具自己不碰数据源，统一通过服务访问。
	orders *service.OrderService
}

// NewQueryOrderTool 创建订单查询工具。
// 传入空服务时自动创建一个默认实例，保证工具始终可用，不会在调用时空指针崩溃。
func NewQueryOrderTool(orders *service.OrderService) *QueryOrderTool {
	if orders == nil {
		orders = service.NewOrderService()
	}
	return &QueryOrderTool{orders: orders}
}

// Name 返回工具名。模型调用时用这个名字指定目标，必须和 Schema 里的一致。
func (t *QueryOrderTool) Name() string { return "queryOrder" }

// Schema 声明工具定义，决定模型能看到什么说明、能传什么参数。
func (t *QueryOrderTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name: t.Name(),
		// 描述里明确“仅用于电商售后场景，不执行退款”，
		// 是为了防止模型把查询工具当成退款工具，越权办事。
		Description: "按订单号查询电商订单及售后状态。仅用于电商售后场景，不执行退款。",
		Parameters: tool.ParameterSchema{
			// 参数是一个对象，这是 OpenAI 函数调用协议的要求。
			Type: "object",
			Properties: map[string]tool.Property{
				// 给示例值能显著提高模型生成正确订单号的概率。
				"order_id": {Type: "string", Description: "要查询的订单号，例如 S0123。"},
			},
			// 订单号是唯一参数，也是唯一的必填项。
			Required: []string{"order_id"},
		},
	}
}

// Execute 执行订单查询。
//
// 三步：解析参数 → 校验参数 → 交给业务服务。任何一步失败都把错误交给注册表，
// 由上层包装成 tool 消息回给模型，让模型自己修正。
func (t *QueryOrderTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	// 把模型给的 JSON 参数解析成强类型结构。类型不符会在这里失败。
	params, err := tool.ParseArguments[QueryOrderParams](args)
	if err != nil {
		return nil, err
	}
	// 参数格式对不代表内容对，空字符串仍然要挡掉：
	// 直接拿空订单号去查会返回“订单不存在”，模型会误判成订单真的不存在。
	if strings.TrimSpace(params.OrderID) == "" {
		return nil, fmt.Errorf("queryOrder 参数校验失败：order_id 不能为空")
	}
	// 交给业务服务查询。订单不存在时由服务返回明确的错误。
	return t.orders.GetByID(params.OrderID)
}
