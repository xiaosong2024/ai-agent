// 本文件负责工具调用的分发、panic 保护和结果序列化。
// 它不负责请求大模型，也不维护 messages；这些职责由 cmd/agent/main.go 的 Agent 循环承担。
package tool

import (
	"encoding/json"
	"fmt"
)

// ExecuteResult 是本地工具执行后的统一结果。
//
// ToolCallID 用于回传 role=tool 消息时匹配模型上一轮返回的 tool_call_id。
// ToolName 记录实际执行的工具名，方便日志和调试。
// Content 是要回传给大模型的 JSON 字符串。
type ExecuteResult struct {
	ToolCallID string
	ToolName   string
	Content    string
}

// ExecuteSafe 是 Execute 的 panic 保护版本。
//
// 单个工具内部出现空指针、越界等 panic 时，不应让整个 Agent 进程崩溃。
// 这里把 panic 转成普通 error，由调用方包装成 role=tool 的错误结果回传给模型。
func ExecuteSafe(parsed ParsedToolCall) (result ExecuteResult, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("工具执行发生 panic：%v", recovered)
		}
	}()

	return Execute(parsed)
}

// Execute 执行一次已经解析完成的工具调用。
//
// 它只负责：
// 1. 根据 ToolName 找到本地函数；
// 2. 把 ParsedToolCall 中的参数传给对应函数；
// 3. 把成功结果或错误信息序列化成 JSON 字符串。
//
// 这里不负责调用大模型，也不负责维护 messages；那部分由 main 中的 Agent 循环处理。
func Execute(parsed ParsedToolCall) (ExecuteResult, error) {
	// 第一段：按工具名分发到对应本地函数；这里只负责执行和结果序列化，不调用大模型。
	switch parsed.ToolName {
	case "queryOrder":
		// 解析层已经校验过参数，但分发层仍做一次空指针保护，避免异常调用导致 panic。
		if parsed.QueryOrder == nil {
			return ExecuteResult{}, fmt.Errorf("queryOrder 参数为空")
		}

		// 第二段：调用本地 Mock 查询函数；真实项目中这里会替换为订单服务或数据库查询。
		order, err := QueryOrder(parsed.QueryOrder.OrderID)
		if err != nil {
			// 业务执行失败也包装成工具结果，方便模型看到错误并决定是否重试。
			return newToolErrorResult(parsed, err)
		}

		// 第三段：执行成功后，将结果序列化成 JSON 字符串，作为 role=tool 消息内容回传给模型。
		content, err := marshalToolResult(order)
		if err != nil {
			return ExecuteResult{}, err
		}

		return ExecuteResult{
			ToolCallID: parsed.ToolCallID,
			ToolName:   parsed.ToolName,
			Content:    content,
		}, nil

	case "applyRefund":
		// 退款属于有副作用操作；当前仍是 Mock，但分发层同样先保护参数结构。
		if parsed.ApplyRefund == nil {
			return ExecuteResult{}, fmt.Errorf("applyRefund 参数为空")
		}

		// 第四段：把解析后的参数转换成 Mock 退款请求并执行。
		refundResult, err := ApplyRefund(RefundRequest{
			OrderID: parsed.ApplyRefund.OrderID,
			Amount:  parsed.ApplyRefund.Amount,
			Reason:  parsed.ApplyRefund.Reason,
		})
		if err != nil {
			// 退款业务失败时，把错误包装成模型可读的工具结果。
			return newToolErrorResult(parsed, err)
		}

		// 第五段：序列化退款结果并返回给 Agent 循环。
		content, err := marshalToolResult(refundResult)
		if err != nil {
			return ExecuteResult{}, err
		}

		return ExecuteResult{
			ToolCallID: parsed.ToolCallID,
			ToolName:   parsed.ToolName,
			Content:    content,
		}, nil

	default:
		// 未知工具属于程序级分发错误，直接返回 Go error。
		return ExecuteResult{}, fmt.Errorf("未知工具：%s", parsed.ToolName)
	}
}

// marshalToolResult 把工具返回值序列化为 JSON 字符串。
// 回传给模型的 tool 消息 content 必须是字符串，所以这里不能直接传结构体。
func marshalToolResult(value any) (string, error) {
	bytes, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("序列化工具结果失败：%w", err)
	}
	return string(bytes), nil
}

// newToolErrorResult 把工具执行错误包装成模型可读的 JSON。
//
// 即使本地工具执行失败，也建议把错误结果回传给模型，让模型决定是否换参数重试或向用户说明。
// 只有“工具名未知、参数结构缺失、结果序列化失败”这类程序级错误才直接返回 Go error。
func newToolErrorResult(parsed ParsedToolCall, err error) (ExecuteResult, error) {
	errorPayload := struct {
		OK      bool   `json:"ok"`
		Tool    string `json:"tool"`
		Message string `json:"message"`
	}{
		OK:      false,
		Tool:    parsed.ToolName,
		Message: err.Error(),
	}

	content, marshalErr := marshalToolResult(errorPayload)
	if marshalErr != nil {
		return ExecuteResult{}, marshalErr
	}

	return ExecuteResult{
		ToolCallID: parsed.ToolCallID,
		ToolName:   parsed.ToolName,
		Content:    content,
	}, nil
}
