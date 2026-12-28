// Package tools 包含 Agent 可调用的具体工具实现。
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"ai-agent/internal/service"
	"ai-agent/internal/tool"
)

// QueryOrderParams 是 queryOrder 工具参数。
type QueryOrderParams struct {
	OrderID string `json:"order_id"`
}

// QueryOrderTool 查询订单。
type QueryOrderTool struct {
	orders *service.OrderService
}

// NewQueryOrderTool 创建订单查询工具。
func NewQueryOrderTool(orders *service.OrderService) *QueryOrderTool {
	if orders == nil {
		orders = service.NewOrderService()
	}
	return &QueryOrderTool{orders: orders}
}

func (t *QueryOrderTool) Name() string { return "queryOrder" }

func (t *QueryOrderTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "按订单号查询电商订单及售后状态。仅用于电商售后场景，不执行退款。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				"order_id": {Type: "string", Description: "要查询的订单号，例如 S0123。"},
			},
			Required: []string{"order_id"},
		},
	}
}

func (t *QueryOrderTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	params, err := tool.ParseArguments[QueryOrderParams](args)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.OrderID) == "" {
		return nil, fmt.Errorf("queryOrder 参数校验失败：order_id 不能为空")
	}
	return t.orders.GetByID(params.OrderID)
}
