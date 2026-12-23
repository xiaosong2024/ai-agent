// Package tool 定义 Agent 可调用的工具 Schema、参数解析、本地 Mock 执行和调试工具。
//
// 当前工具执行不连接真实订单系统，也不会产生真实退款；它主要用于打通
// “模型返回 tool_calls → Go 解析参数 → 本地执行 → 结果回传模型”的闭环。
package tool

// Tool 是发给 DeepSeek 的工具定义，对应 Chat Completions 请求里的 tools 数组元素。
type Tool struct {
	Type     string       `json:"type"`
	Function FunctionSpec `json:"function"`
}

// FunctionSpec 描述一个可被模型调用的函数。
type FunctionSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  ParameterSchema `json:"parameters"`
}

// ParameterSchema 是 JSON Schema 的最小子集。
type ParameterSchema struct {
	Type       string              `json:"type"`
	Properties map[string]Property `json:"properties"`
	Required   []string            `json:"required,omitempty"`
}

// Property 描述单个参数。
type Property struct {
	Type        string `json:"type"`
	Description string `json:"description"`
}

// Definitions 返回当前售后 Agent 暴露给模型的工具清单。
// 今天只负责让模型认识工具；真正执行仍由 Go 代码完成。
func Definitions() []Tool {
	return []Tool{
		{
			Type: "function",
			Function: FunctionSpec{
				Name:        "queryOrder",
				Description: "按订单号查询电商订单及售后状态。仅用于电商售后场景，不执行退款。",
				Parameters: ParameterSchema{
					Type: "object",
					Properties: map[string]Property{
						"order_id": {
							Type:        "string",
							Description: "要查询的订单号，例如 S0123。",
						},
					},
					Required: []string{"order_id"},
				},
			},
		},
		{
			Type: "function",
			Function: FunctionSpec{
				Name:        "applyRefund",
				Description: "为指定订单提交退款申请。退款属于有副作用操作，必须确认用户已明确授权，并提供订单号、退款金额和退款原因。",
				Parameters: ParameterSchema{
					Type: "object",
					Properties: map[string]Property{
						"order_id": {
							Type:        "string",
							Description: "要退款的订单号，例如 S0123。",
						},
						"amount": {
							Type:        "number",
							Description: "退款金额，单位为人民币元，必须大于 0。",
						},
						"reason": {
							Type:        "string",
							Description: "退款原因，例如商品质量问题。",
						},
					},
					Required: []string{"order_id", "amount", "reason"},
				},
			},
		},
	}
}
