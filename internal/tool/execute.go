// 本文件负责工具调用的分发、panic 保护和结果序列化。
// 它不负责请求大模型，也不维护 messages；这些职责由 cmd/agent/main.go 的 Agent 循环承担。
package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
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
func ExecuteSafe(parsed ParsedToolCall, store *RefundStore) (result ExecuteResult, err error) {
	// 用 defer 捕获工具内部的 panic，避免单个工具异常导致整个 Agent 进程退出。
	defer func() {
		// 只有在程序调用出错的情况下，才会有 err 级别的错误。
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("工具执行发生 panic：%v", recovered)
		}
	}()

	// 正常情况下继续执行统一分发逻辑。
	return Execute(parsed, store)
}

// Execute 执行一次已经解析完成的工具调用。
//
// 它只负责：
// 1. 根据 ToolName 找到本地函数；
// 2. 把 ParsedToolCall 中的参数传给对应函数；
// 3. 把成功结果序列化成 JSON 字符串；执行失败时直接返回 error。
//
// 这里不负责调用大模型，也不负责维护 messages；那部分由 main 中的 Agent 循环处理。
// 退款相关工具需要传入退款申请仓储，因为创建申请、确认和幂等执行都依赖持久化状态。
func Execute(parsed ParsedToolCall, store *RefundStore) (ExecuteResult, error) {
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
			// 工具执行失败直接返回 Go error，由 Agent 循环统一组装错误消息。
			return ExecuteResult{}, err
		}

		// 第三段：执行成功后，将结果序列化成 JSON 字符串，作为 role=tool 消息内容回传给模型。
		content, err := marshalToolResult(order)
		if err != nil {
			return ExecuteResult{}, err
		}

		// 保留工具调用 ID 和工具名，方便上层匹配协议和记录日志。
		return ExecuteResult{
			ToolCallID: parsed.ToolCallID,
			ToolName:   parsed.ToolName,
			Content:    content,
		}, nil

	case "applyRefund":
		// 创建退款申请前再次确认参数结构存在。
		if parsed.ApplyRefund == nil {
			return ExecuteResult{}, fmt.Errorf("applyRefund 参数为空")
		}

		// 退款申请需要仓储保存待确认单据。
		if store == nil {
			return ExecuteResult{}, fmt.Errorf("退款工具需要退款申请仓储，但仓储为空")
		}

		// 第一次调用只创建待确认申请，不执行退款。
		app, err := CreateRefundApplication(RefundRequest{
			OrderID: parsed.ApplyRefund.OrderID,
			Amount:  parsed.ApplyRefund.Amount,
			Reason:  parsed.ApplyRefund.Reason,
		})
		if err != nil {
			return ExecuteResult{}, err
		}

		// 将申请写入本地 JSON 存储，后续确认和取消都围绕这个申请 ID 进行。
		if err := store.CreateApplication(app, time.Now()); err != nil {
			return ExecuteResult{}, err
		}

		// 把申请 ID、金额、有效期和确认要求回传给模型，让模型向用户展示确认卡片。
		content, err := marshalToolResult(map[string]any{
			"ok":                    true,
			"status":                PendingStatusWaiting,
			"application_id":        app.ApplicationID,
			"idempotency_key":       app.IdempotencyKey,
			"order_id":              app.Request.OrderID,
			"amount":                app.Request.Amount,
			"reason":                app.Request.Reason,
			"expires_at":            app.ExpiresAt,
			"requires_confirmation": true,
			"message":               "退款申请已创建。请向用户展示订单号、金额和原因，并等待用户明确确认；用户确认前不要执行退款。",
		})
		if err != nil {
			return ExecuteResult{}, err
		}

		return ExecuteResult{
			ToolCallID: parsed.ToolCallID,
			ToolName:   parsed.ToolName,
			Content:    content,
		}, nil

	case "confirmRefund":
		// 确认动作必须依赖退款申请仓储，因为要检查申请是否存在、是否过期、是否已执行。
		if store == nil {
			return ExecuteResult{}, fmt.Errorf("confirmRefund 需要退款申请仓储，但仓储为空")
		}

		// 按钮事件应携带 application_id；如果模型没有传，也不能猜测当前申请。
		if parsed.ConfirmRefund == nil || strings.TrimSpace(parsed.ConfirmRefund.ApplicationID) == "" {
			return ExecuteResult{}, fmt.Errorf("confirmRefund 缺少 application_id")
		}

		// 按申请 ID 做状态迁移，避免旧卡片或错误申请触发退款。
		app, err := store.ConfirmApplication(parsed.ConfirmRefund.ApplicationID, time.Now())
		if err != nil {
			return ExecuteResult{}, err
		}

		// 使用申请中固化的订单号、金额和原因执行退款，不接受模型临时修改参数。
		refundResult, err := ConfirmAndExecuteRefund(*app)
		if err != nil {
			// 只有确认尚未进入真实退款渠道的可重试错误，才恢复为等待确认。
			// 如果错误发生在渠道受理之后，不能自动恢复，否则再次确认可能造成重复退款。
			if isRetryableRefundExecutionError(err) {
				if reopenErr := store.ReopenAfterExecutionFailure(app.ApplicationID, time.Now()); reopenErr != nil {
					return ExecuteResult{}, fmt.Errorf("退款执行失败，且恢复申请状态失败：%w；原始错误：%v", reopenErr, err)
				}
			}
			return ExecuteResult{}, err
		}

		// 退款渠道受理成功后，才把申请标记为已执行。
		if err := store.MarkExecuted(app.ApplicationID, refundResult.RefundID, refundResult.Message, time.Now()); err != nil {
			return ExecuteResult{}, err
		}

		// 序列化退款结果，供模型生成最终回复。
		content, err := marshalToolResult(refundResult)
		if err != nil {
			return ExecuteResult{}, err
		}
		return ExecuteResult{
			ToolCallID: parsed.ToolCallID,
			ToolName:   parsed.ToolName,
			Content:    content,
		}, nil

	case "cancelRefund":
		// 取消动作同样必须依赖退款申请仓储，并校验申请 ID。
		if store == nil {
			return ExecuteResult{}, fmt.Errorf("cancelRefund 需要退款申请仓储，但仓储为空")
		}
		if parsed.CancelRefund == nil || strings.TrimSpace(parsed.CancelRefund.ApplicationID) == "" {
			return ExecuteResult{}, fmt.Errorf("cancelRefund 缺少 application_id")
		}

		// 按申请 ID 取消，避免取消到其他退款单。
		app, err := store.CancelApplication(parsed.CancelRefund.ApplicationID, time.Now())
		if err != nil {
			return ExecuteResult{}, err
		}

		// 返回取消结果，让模型明确告知用户退款不会执行。
		content, err := marshalToolResult(map[string]any{
			"ok":             true,
			"status":         PendingStatusCancelled,
			"application_id": app.ApplicationID,
			"message":        "退款申请已取消，不会执行退款。",
		})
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

// isRetryableRefundExecutionError 判断退款执行失败后是否可以安全恢复到等待确认。
//
// 当前 Mock 实现没有真实渠道超时，因此订单查询、金额校验、订单状态变化等
// 尚未进入退款受理阶段的错误可以重试。真实接入支付渠道后，网络超时、
// 5xx、受理结果未知等错误必须进入“待人工核对”状态，不能自动重新执行。
func isRetryableRefundExecutionError(err error) bool {
	// 状态过期、已取消、已执行等错误不能通过恢复状态来绕过。
	if errors.Is(err, ErrPendingExpired) ||
		errors.Is(err, ErrAlreadyCancelled) ||
		errors.Is(err, ErrAlreadyExecuted) {
		return false
	}

	// 目前 Mock 退款执行函数只会在订单查询、参数校验和订单不可退款阶段失败，
	// 这些失败都发生在真实退款受理之前，可以恢复并允许用户重新确认。
	return true
}

// marshalToolResult 把工具返回值序列化为 JSON 字符串。
// 回传给模型的 tool 消息 content 必须是字符串，所以这里不能直接传结构体。
func marshalToolResult(value any) (string, error) {
	// 工具结果必须序列化为 JSON 字符串，因为模型协议中的 tool content 是字符串。
	bytes, err := json.Marshal(value)
	if err != nil {
		return "", fmt.Errorf("序列化工具结果失败：%w", err)
	}
	return string(bytes), nil
}

// MarshalToolErrorMessage 把解析或执行错误包装成模型可读的 tool 消息内容。
//
// 返回的 JSON 会作为 role=tool 消息的 content 回传，让模型知道是哪个工具、
// 因为什么失败，并决定是否修正参数重试、转人工或向用户说明。
// 该函数放在 tool 包内，是因为结构化动作处理器也需要生成工具错误消息。
func MarshalToolErrorMessage(toolCallID, toolName string, err error) (string, error) {
	// 工具调用 ID 目前不放进错误 JSON，因为它已经通过 role=tool 消息的
	// tool_call_id 字段关联；这里保留参数是为了和调用链保持一致。
	_ = toolCallID

	// 构造模型可读的错误结构，明确告诉模型工具失败以及失败原因。
	payload := struct {
		OK      bool   `json:"ok"`
		Tool    string `json:"tool"`
		Message string `json:"message"`
	}{
		OK:      false,
		Tool:    toolName,
		Message: err.Error(),
	}

	// 序列化失败属于程序异常，需要返回给上层处理。
	bytes, marshalErr := json.Marshal(payload)
	if marshalErr != nil {
		return "", fmt.Errorf("序列化工具错误结果失败：%w", marshalErr)
	}
	return string(bytes), nil
}
