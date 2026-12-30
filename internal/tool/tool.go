// Package tool 定义 Agent 工具的通用契约：接口、调用参数、执行结果、函数定义。
//
// 具体工具实现放在 internal/tool/tools 包；本包不包含订单、退款等业务流程，
// 只提供“任何工具都长什么样、怎么被调用、结果怎么回给模型”这套骨架。
// 这样新增工具时不用改模型循环，只要实现接口并注册进去。
package tool

import (
	// context 让工具执行能感知超时和取消，避免慢工具把整轮对话拖死。
	"context"
	// encoding/json 负责工具入参的反序列化和结果的序列化。
	"encoding/json"
	// fmt 用于包装错误信息。
	"fmt"
)

// ToolCall 是模型返回的一次工具调用，对应 OpenAI 协议里的 tool_calls 元素。
type ToolCall struct {
	// ID 由模型生成，用于把后续的工具结果和这次调用配对，必须原样回传。
	ID string
	// Name 是要调用的工具名，注册表按它分发。
	Name string
	// Arguments 是模型生成的 JSON 参数，原样保留，由具体工具自己反序列化。
	// 用 RawMessage 而不是 map，是为了不丢失精度、也避免多一次转换。
	Arguments json.RawMessage
}

// ExecuteResult 是工具执行后回传给模型的统一结果。
type ExecuteResult struct {
	// ToolCallID 是配对用的调用 ID，必须和对应 ToolCall 的 ID 一致。
	ToolCallID string
	// ToolName 是工具名，写进历史后可据此识别是哪类结果（引用回填就靠它认知识库工具）。
	ToolName string
	// Content 是已经序列化好的 JSON 字符串，直接作为 tool 消息的正文。
	Content string
}

// Tool 是所有可被模型调用的工具必须实现的接口。
//
// 三个方法各司其职：Name 用于注册和分发，Schema 用于告诉模型怎么调用，
// Execute 负责真正干活。注册表只认这个接口，不认具体类型。
type Tool interface {
	// Name 返回工具的唯一名字，必须和 Schema 里的 Name 一致。
	Name() string
	// Schema 返回发给模型的函数定义，决定模型能传哪些参数。
	Schema() FunctionSpec
	// Execute 执行工具。args 是模型生成的 JSON 参数，返回值会被序列化成 JSON 回传。
	// 返回 error 表示这次调用失败，错误会被包装成 tool 消息让模型自己修正。
	Execute(ctx context.Context, args json.RawMessage) (any, error)
}

// FunctionSpec 描述发给模型的函数定义。
// 结构对应 OpenAI 的 function 字段，字段名不能随意改。
type FunctionSpec struct {
	// Name 是函数名，模型调用时用它指定目标。
	Name string `json:"name"`
	// Description 是给模型看的说明，写得越清楚，模型选错工具的概率越低。
	Description string `json:"description"`
	// Parameters 是参数结构，用 JSON Schema 的子集描述。
	Parameters ParameterSchema `json:"parameters"`
}

// ParameterSchema 是 JSON Schema 的最小子集。
// 只支持对象类型加若干属性，足够覆盖当前所有工具，也避免引入完整 schema 校验库。
type ParameterSchema struct {
	// Type 固定是 object，表示参数是一个对象。
	Type string `json:"type"`
	// Properties 是参数名到参数描述的映射。
	Properties map[string]Property `json:"properties"`
	// Required 列出必填参数名，omitempty 是为了没有必填项时不输出空数组。
	Required []string `json:"required,omitempty"`
}

// Property 描述单个参数。
// 目前只支持基本类型和一句说明，复杂的嵌套结构暂不需要。
type Property struct {
	// Type 是 JSON 类型，例如 string、integer。
	Type string `json:"type"`
	// Description 告诉模型这个参数的用途和取值要求。
	Description string `json:"description"`
}

// Definition 是发给模型的完整工具结构。
// 外层固定 type 是 function，这是 OpenAI 协议的规定格式。
type Definition struct {
	// Type 当前恒为 "function"。
	Type string `json:"type"`
	// Function 是具体的函数定义。
	Function FunctionSpec `json:"function"`
}

// MarshalResult 把工具返回值序列化为模型可读取的 JSON 字符串。
//
// 统一在这里序列化，是为了保证所有工具回给模型的都是同一套格式，
// 不会出现某个工具返回裸文本、另一个返回 JSON 的混乱情况。
func MarshalResult(value any) (string, error) {
	// 直接序列化任意值。结构体、切片、map 都能处理，标量也可以。
	bytes, err := json.Marshal(value)
	// 序列化失败通常意味着值里含有无法表示的字段（比如循环引用），属于代码问题。
	if err != nil {
		return "", fmt.Errorf("序列化工具结果失败：%w", err)
	}
	return string(bytes), nil
}

// MarshalErrorMessage 把工具错误包装成模型可读的 JSON。
//
// 不直接把 error 文本丢给模型，是因为裸文本模型不容易分辨这是“失败”还是“正常返回”。
// 包成带 ok=false 的结构后，模型能明确知道这次调用没成功。
func MarshalErrorMessage(toolName string, err error) (string, error) {
	// 用匿名结构体，避免为一个仅内部使用的格式定义公开类型。
	payload := struct {
		// OK 固定为 false，表示失败。
		OK bool `json:"ok"`
		// Tool 记录是哪个工具失败，方便模型判断要不要换个工具。
		Tool string `json:"tool"`
		// Message 是错误描述，模型据此修正参数。
		Message string `json:"message"`
	}{
		OK:      false,
		Tool:    toolName,
		Message: err.Error(),
	}
	// 这里几乎不会失败，因为三个字段都是字符串和布尔值。
	bytes, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return "", fmt.Errorf("序列化工具错误结果失败：%w", marshalErr)
	}
	return string(bytes), nil
}
