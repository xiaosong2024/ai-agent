// 本文件处理按钮、卡片或选项回调产生的结构化动作。
//
// 它和普通文本消息的区别是：
// 文本消息需要重新调用 LLM 理解；动作消息已经明确表达用户选择，
// 因此可以直接进入程序校验和工具执行链路。
package tool

import (
	"encoding/json"
	"fmt"
	"time"
)

// ActionResult 是结构化动作处理后的统一结果。
//
// AssistantMessage 是需要追加到对话历史中的 assistant 工具调用消息。
// ToolMessage 是工具执行结果消息。
// 两者分开保存，是因为 DeepSeek 协议要求 assistant.tool_calls 和 tool 消息成对出现。
type ActionResult struct {
	AssistantMessage llmMessageLike `json:"-"`
	ToolMessage      llmMessageLike `json:"-"`
	ExecuteResult    ExecuteResult  `json:"-"`
}

// llmMessageLike 是动作处理器需要的最小消息结构。
//
// 这里不直接依赖 llm 包，避免 tool 包和 llm 包形成循环依赖；
// cmd/agent 层可以把该结构转换成 llm.Message。
type llmMessageLike struct {
	Role       string
	Name       string
	ToolCallID string
	Content    string
	ToolCalls  []ToolCallLike
}

// ToolCallLike 是动作处理器生成的工具调用结构。
type ToolCallLike struct {
	ID        string
	Type      string
	Name      string
	Arguments string
}

// HandleUserAction 处理一个明确的按钮动作。
//
// 处理顺序：
// 1. 校验输入类型和动作名称；
// 2. 生成一条 assistant tool_call，保证后续 tool 消息协议完整；
// 3. 解析工具参数；
// 4. 调用统一执行器；
// 5. 返回 assistant 消息和 tool 消息，由上层追加到 messages。
func HandleUserAction(input UserInput, store *RefundStore) (ActionResult, error) {
	// 第一步：先做协议层校验，防止空仓储、空申请 ID 或未知动作进入执行器。
	if err := input.Validate(); err != nil {
		return ActionResult{}, err
	}

	// 第二步：确认当前入口只处理结构化动作，普通文本应走模型理解链路。
	if !input.IsAction() {
		return ActionResult{}, fmt.Errorf("HandleUserAction 只处理结构化动作，收到的是文本消息")
	}

	// 第三步：动作执行依赖退款申请仓储，仓储为空时不能继续。
	if store == nil {
		return ActionResult{}, ErrRefundStoreNil
	}

	// 第四步：把前端动作名称映射成实际工具名。
	toolName := ""
	switch input.Action {
	case ActionConfirmRefund:
		toolName = "confirmRefund"
	case ActionCancelRefund:
		toolName = "cancelRefund"
	default:
		return ActionResult{}, ErrUnsupportedAction
	}

	// 第五步：生成工具调用 ID。真实服务端可以使用事件 ID 或数据库生成的唯一 ID。
	callID := fmt.Sprintf("action-%s-%d", toolName, time.Now().UnixNano())

	// 第六步：按钮动作只携带申请 ID，不携带金额、原因等业务参数。
	// 这些参数必须使用创建申请时已经固化的数据，防止前端篡改。
	arguments, err := json.Marshal(map[string]string{
		"application_id": input.ApplicationID,
	})
	if err != nil {
		return ActionResult{}, fmt.Errorf("序列化动作参数失败：%w", err)
	}

	// 第七步：构造 assistant 工具调用消息。
	// 这条消息必须和后续 role=tool 消息成对出现，否则模型协议不完整。
	// 首先追加 【需要执行什么工具的消息体】（下文再加上该工具的执行结果）
	assistantMessage := llmMessageLike{
		Role: "assistant",
		ToolCalls: []ToolCallLike{
			{
				ID:        callID,
				Type:      "function",
				Name:      toolName,
				Arguments: string(arguments),
			},
		},
	}

	// 第八步：解析参数。解析失败时仍然返回 tool 错误消息，让模型知道动作没有执行成功。
	parsed, parseErr := ParseToolCall(callID, toolName, string(arguments)) // 会解析成一个结构体，包含：工具名，参数
	if parseErr != nil {
		// 把解析错误序列化成模型可读的 tool 结果。
		// 工具执行错误的 message 结构体
		errorContent, marshalErr := MarshalToolErrorMessage(callID, toolName, parseErr) // 把工具参数解析错误，构造成模型message
		if marshalErr != nil {
			return ActionResult{}, marshalErr
		}

		// 注意：这里返回 nil error，因为动作已经被处理，错误会通过 tool 消息回传给模型。
		return ActionResult{
			AssistantMessage: assistantMessage,
			// 工具执行结果：消息解析失败了！
			ToolMessage: llmMessageLike{
				Role:       "tool",
				Name:       toolName,
				ToolCallID: callID,
				Content:    errorContent,
			},
		}, nil
	}

	// 第九步：执行动作。执行器内部会校验申请 ID、状态、有效期、幂等和退款业务规则。
	executeResult, execErr := ExecuteSafe(parsed, store)
	if execErr != nil {
		// 执行失败同样包装成 tool 消息，让模型决定如何向用户解释或是否允许重试。
		errorContent, marshalErr := MarshalToolErrorMessage(callID, toolName, execErr)
		if marshalErr != nil {
			return ActionResult{}, marshalErr
		}
		return ActionResult{ // 工具执行失败的模型消息
			AssistantMessage: assistantMessage,
			ToolMessage: llmMessageLike{
				Role:       "tool",
				Name:       toolName,
				ToolCallID: callID,
				Content:    errorContent,
			},
		}, nil
	}

	// 第十步：成功时返回工具结果，上层把 assistant/tool 两条消息追加到历史后继续请求模型。
	return ActionResult{ // 工具执行成功的模型消息
		AssistantMessage: assistantMessage,
		ToolMessage: llmMessageLike{
			Role:       "tool",
			Name:       executeResult.ToolName,
			ToolCallID: executeResult.ToolCallID,
			Content:    executeResult.Content,
		},
		ExecuteResult: executeResult,
	}, nil
}
