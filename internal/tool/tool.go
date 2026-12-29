// Package tool 定义 Agent 工具的通用接口、注册、解析、执行和结果协议。
//
// 具体工具实现放在 internal/tool/tools 包；本包不包含订单、退款等业务流程。
package tool

import (
	"context"
	"encoding/json"
	"fmt"
)

// ToolCall 是模型返回的一次工具调用。
type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
}

// ExecuteResult 是工具执行后回传给模型的统一结果。
type ExecuteResult struct {
	ToolCallID string
	ToolName   string
	Content    string
	// Data 是工具返回的原始值。
	// Content 是给模型看的序列化文本，Data 留给调用方在需要结构化结果时直接用，
	// 例如主流程要用检索结果回填引用来源，就不必再把 Content 反序列化一遍。
	Data any
}

// Tool 是所有可被模型调用的工具必须实现的接口。
type Tool interface {
	Name() string
	Schema() FunctionSpec
	Execute(ctx context.Context, args json.RawMessage) (any, error)
}

// FunctionSpec 描述发给模型的函数定义。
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

// Definition 是发给模型的完整工具结构。
type Definition struct {
	Type     string       `json:"type"`
	Function FunctionSpec `json:"function"`
}

// MarshalResult 把工具返回值序列化为模型可读取的 JSON 字符串。
func MarshalResult(value any) (string, error) {
	bytes, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("序列化工具结果失败：%w", err)
	}
	return string(bytes), nil
}

// MarshalErrorMessage 把工具错误包装成模型可读的 JSON。
func MarshalErrorMessage(toolName string, err error) (string, error) {
	payload := struct {
		OK      bool   `json:"ok"`
		Tool    string `json:"tool"`
		Message string `json:"message"`
	}{
		OK:      false,
		Tool:    toolName,
		Message: err.Error(),
	}
	bytes, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return "", fmt.Errorf("序列化工具错误结果失败：%w", marshalErr)
	}
	return string(bytes), nil
}
