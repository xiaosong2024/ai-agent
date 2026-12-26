// Package tool 定义 Agent 与用户之间的交互输入。
//
// 这里的核心区分是：
// 1. MessageInput 是用户自由输入的文本，需要重新交给 LLM 理解；
// 2. ActionInput 是按钮、卡片或选项回调产生的结构化动作，不需要模型猜测意图。
//
// 这样可以避免把“确认退款”这种高风险动作，交给关键词匹配或模型自由判断。
package tool

import (
	"errors"
	"strings"
	"time"
)

// InputType 表示用户输入的类型。
type InputType string

const (
	// InputTypeMessage 表示普通文本消息，例如“订单号是 S0123”“金额能不能改成 300”。
	InputTypeMessage InputType = "message"

	// InputTypeAction 表示明确的结构化动作，例如点击“确认退款”“取消退款”。
	InputTypeAction InputType = "action"
)

// ActionName 是当前系统支持的结构化动作。
//
// 后续接入前端时，按钮的 action 字段应使用这些常量，而不是让前端传任意字符串。
type ActionName string

const (
	// ActionConfirmRefund 表示用户点击了“确认退款”。
	ActionConfirmRefund ActionName = "confirm_refund"

	// ActionCancelRefund 表示用户点击了“取消退款”。
	ActionCancelRefund ActionName = "cancel_refund"
)

// 交互输入校验错误。
var (
	// ErrMissingSessionID 表示输入没有携带会话 ID。
	ErrMissingSessionID = errors.New("缺少 session_id")

	// ErrEmptyMessage 表示文本消息为空。
	ErrEmptyMessage = errors.New("文本消息不能为空")

	// ErrUnsupportedAction 表示动作类型不受支持。
	ErrUnsupportedAction = errors.New("不支持的动作类型")

	// ErrMissingApplicationID 统一定义在 refund_store.go，避免重复声明。

	// ErrUnknownInputType 表示输入类型既不是文本也不是动作。
	ErrUnknownInputType = errors.New("未知输入类型")
)

// UserInput 是进入 Agent 运行时的统一输入。
//
// 一个输入只能是文本消息或结构化动作中的一种。
// 这样主循环可以明确决定：文本走模型，动作走程序校验和工具执行。
type UserInput struct {
	// Type 标识输入类型，决定后续处理通道。
	Type InputType `json:"type"`

	// SessionID 用于找到对应会话和待确认申请。
	SessionID string `json:"session_id,omitempty"`

	// Message 是普通文本内容。Type=message 时使用。
	Message string `json:"message,omitempty"`

	// Action 是按钮或卡片动作名称。Type=action 时使用。
	Action ActionName `json:"action,omitempty"`

	// ApplicationID 是动作关联的退款申请 ID。
	// 前端点击某个申请的按钮时必须带上，避免误操作其他申请。
	ApplicationID string `json:"application_id,omitempty"`

	// EventID 是前端事件唯一 ID，用于幂等和日志排查。
	EventID string `json:"event_id,omitempty"`

	// OccurredAt 是事件发生时间。服务端也可以在收到请求时补全。
	OccurredAt time.Time `json:"occurred_at,omitempty"`
}

// NewMessageInput 创建一条普通文本输入。
//
// 文本输入会进入 Agent Loop，由模型结合历史消息、RAG 和工具结果重新规划。
func NewMessageInput(sessionID, message string) UserInput {
	// 文本消息统一去除首尾空白，避免纯空格进入模型。
	return UserInput{
		Type:      InputTypeMessage,
		SessionID: sessionID,
		Message:   strings.TrimSpace(message),
	}
}

// NewActionInput 创建一个结构化按钮动作。
//
// 动作输入不经过关键词识别，也不要求模型判断用户是否同意；
// 但最终仍要经过会话状态、申请 ID、有效期和幂等校验。
func NewActionInput(sessionID, applicationID string, action ActionName, eventID string) UserInput {
	// 结构化动作记录事件发生时间，后续可用于日志、审计和幂等排查。
	return UserInput{
		Type:          InputTypeAction,
		SessionID:     sessionID,
		Action:        action,
		ApplicationID: applicationID,
		EventID:       eventID,
		OccurredAt:    time.Now(),
	}
}

// IsMessage 判断当前输入是否为自由文本。
func (in UserInput) IsMessage() bool {
	// 只有明确标记为文本消息的输入才进入模型理解链路。
	return in.Type == InputTypeMessage
}

// IsAction 判断当前输入是否为按钮动作。
func (in UserInput) IsAction() bool {
	// 只有明确标记为按钮、卡片或选项回调的输入才进入结构化动作链路。
	return in.Type == InputTypeAction
}

// Validate 检查输入的基础完整性。
//
// 这里只做协议层校验；退款申请是否存在、是否过期、是否已执行，
// 仍由 RefundStore 和工具执行器负责。
func (in UserInput) Validate() error {
	// 会话 ID 是后续恢复会话状态的必要字段。
	if strings.TrimSpace(in.SessionID) == "" {
		return ErrMissingSessionID
	}

	// 根据输入类型执行不同的协议校验。
	switch in.Type {
	case InputTypeMessage:
		// 普通文本不能是空字符串，否则没有必要重新调用模型。
		if strings.TrimSpace(in.Message) == "" {
			return ErrEmptyMessage
		}

	case InputTypeAction:
		// 动作必须是系统已经定义的按钮行为，不能接受任意字符串。
		if in.Action != ActionConfirmRefund && in.Action != ActionCancelRefund {
			return ErrUnsupportedAction
		}

		// 高风险动作必须关联具体申请，防止前端误传或重复操作。
		if strings.TrimSpace(in.ApplicationID) == "" {
			return ErrMissingApplicationID
		}

	default:
		// 未知输入类型不能进入主循环，避免被错误当成文本或动作。
		return ErrUnknownInputType
	}

	// 所有协议字段校验通过后，才允许进入模型或工具执行链路。
	return nil
}
