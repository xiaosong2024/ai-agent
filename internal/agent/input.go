// Package agent 负责用户输入、结构化动作和 Agent 编排。
package agent

import (
	// encoding/json 解析结构化的用户输入。
	"encoding/json"
	// fmt 构造带上下文的中文错误。
	"fmt"
	// strings 判断 application_id 是否只有空白。
	"strings"
)

// InputType 表示用户输入类型。
// 用一个自定义字符串类型而不是 bool，是为了将来能加更多入口（比如图片、按钮回调）。
type InputType string

const (
	// InputTypeMessage 是普通自然语言消息，会走模型。
	InputTypeMessage InputType = "message"
	// InputTypeAction 是结构化动作，走确定性代码，不经过模型。
	InputTypeAction InputType = "action"
)

// ActionType 表示结构化用户动作。
// 两个动作都涉及退款，属于高风险操作，所以必须由用户显式触发而不是模型自己决定。
type ActionType string

const (
	// ActionConfirmRefund 表示用户点了“确认退款”。
	ActionConfirmRefund ActionType = "confirm_refund"
	// ActionCancelRefund 表示用户点了“取消退款”。
	ActionCancelRefund ActionType = "cancel_refund"
)

// UserInput 是 Agent 接收到的统一输入。
// 文本和动作字段放在同一个结构体里，靠 Type 区分，
// 这样上层只需要一个入口，不用维护两条调用链。
type UserInput struct {
	// Type 决定走哪条处理链，空值按 message 处理。
	Type InputType `json:"type"`
	// Text 是自然语言内容，只有 message 类型才有。
	Text string `json:"text,omitempty"`
	// Action 是动作类型，只有 action 类型才有。
	Action ActionType `json:"action,omitempty"`
	// ApplicationID 是动作作用的退款申请，防止动作落到错误的对象上。
	ApplicationID string `json:"application_id,omitempty"`
	// Payload 是动作的附加参数，预留给将来的带表单动作。
	Payload map[string]any `json:"payload,omitempty"`
}

// NewMessageInput 创建普通文本输入。
// 供命令行等内部调用方使用，避免它们手写结构体时漏字段。
func NewMessageInput(text string) UserInput {
	return UserInput{Type: InputTypeMessage, Text: text}
}

// NewActionInput 创建结构化动作输入。
// applicationID 必填，因为动作必须明确作用在哪个退款单上。
func NewActionInput(action ActionType, applicationID string, payload map[string]any) UserInput {
	return UserInput{
		Type:          InputTypeAction,
		Action:        action,
		ApplicationID: applicationID,
		Payload:       payload,
	}
}

// ParseInput 从 JSON 解析用户输入。
// 解析后做一层语义校验：宁可在这里报错，也不要让缺 action 的输入流到下游。
func ParseInput(raw string) (UserInput, error) {
	var input UserInput
	// JSON 语法错误直接返回，包装后带上“解析用户输入失败”的前缀便于定位。
	if err := json.Unmarshal([]byte(raw), &input); err != nil {
		return UserInput{}, fmt.Errorf("解析用户输入失败：%w", err)
	}
	// 不传 type 时默认当普通消息，降低调用方负担。
	if input.Type == "" {
		input.Type = InputTypeMessage
	}
	// 只认这两种类型，拼错或传新类型都会被挡住。
	if input.Type != InputTypeMessage && input.Type != InputTypeAction {
		return UserInput{}, fmt.Errorf("不支持的输入类型：%s", input.Type)
	}
	// 动作输入必须同时带 action 和 application_id，否则下游无法执行。
	if input.Type == InputTypeAction {
		if input.Action == "" {
			return UserInput{}, fmt.Errorf("动作输入缺少 action")
		}
		// 用 TrimSpace 判空，防止传进来一个纯空格。
		if strings.TrimSpace(input.ApplicationID) == "" {
			return UserInput{}, fmt.Errorf("动作输入缺少 application_id")
		}
	}
	return input, nil
}
