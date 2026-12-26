// 本文件负责解析模型返回的 tool_calls，并把 JSON 参数转换为 Go 结构体。
// 这里只做参数解析和基础校验，不执行订单查询或退款；执行逻辑在 execute.go 中。
package tool

import (
	"encoding/json"
	"fmt"
	"strings"
)

// QueryOrderParams 是 queryOrder 工具的参数结构。
// 模型返回的 arguments 是 JSON 字符串，解析后会得到这个结构体。
type QueryOrderParams struct {
	OrderID string `json:"order_id"`
}

// ApplyRefundParams 是 applyRefund 工具的参数结构。
type ApplyRefundParams struct {
	OrderID string  `json:"order_id"`
	Amount  float64 `json:"amount"`
	Reason  string  `json:"reason"`
}

// ConfirmRefundParams 是确认退款工具的参数。
//
// 确认动作必须携带申请 ID，不能根据当前对话猜测要确认哪一笔退款。
// JSON Schema 也会把 application_id 标记为必填，最终仍由执行器再次校验。
type ConfirmRefundParams struct {
	ApplicationID string `json:"application_id"`
}

// CancelRefundParams 是取消退款工具的参数。
//
// 取消动作同样必须携带申请 ID，避免误取消其他退款申请。
type CancelRefundParams struct {
	ApplicationID string `json:"application_id"`
}

// ParsedToolCall 是 Day 4 的统一解析结果。
// 它只负责把模型返回的工具调用指令变成 Go 数据，不执行本地工具。
type ParsedToolCall struct {
	ToolCallID    string
	ToolName      string
	RawArgs       string
	QueryOrder    *QueryOrderParams
	ApplyRefund   *ApplyRefundParams
	ConfirmRefund *ConfirmRefundParams
	CancelRefund  *CancelRefundParams
}

// ParseToolCall 解析模型返回的一次工具调用。
//
// 输入：
//   - toolCallID：DeepSeek 返回的 tool_call id，Day 5 回传 Tool Result 时要使用
//   - toolName：工具名，例如 queryOrder
//   - argumentsJSON：模型生成的 JSON 字符串，例如 {"order_id":"S0123"}
//
// 输出：
//   - ParsedToolCall：解析后的结构化参数
//   - error：工具名未知、JSON 非法或参数校验失败时返回
func ParseToolCall(toolCallID, toolName, argumentsJSON string) (ParsedToolCall, error) {
	// 第一段：先保留工具调用 ID、工具名和原始 JSON 参数，便于调试和错误回传。
	result := ParsedToolCall{
		ToolCallID: toolCallID,
		ToolName:   toolName,
		RawArgs:    argumentsJSON,
	}

	// 第二段：按工具名选择对应的参数结构进行 JSON 解析和基础校验。
	switch toolName {
	case "queryOrder":
		// queryOrder 只需要订单号。
		var params QueryOrderParams

		// 先把模型生成的 JSON 字符串解析成强类型参数。
		if err := json.Unmarshal([]byte(argumentsJSON), &params); err != nil {
			return result, fmt.Errorf("解析 queryOrder 参数失败：%w", err)
		}

		// JSON 合法不代表业务参数合法，这里继续做非空校验。
		if err := validateQueryOrderParams(params); err != nil {
			return result, err
		}

		// 校验通过后把参数挂到统一解析结果中。
		result.QueryOrder = &params
		return result, nil

	case "applyRefund":
		// applyRefund 需要订单号、退款金额和退款原因。
		var params ApplyRefundParams

		// 解析模型生成的退款参数。
		if err := json.Unmarshal([]byte(argumentsJSON), &params); err != nil {
			return result, fmt.Errorf("解析 applyRefund 参数失败：%w", err)
		}

		// 校验订单号、金额和原因，避免无效参数进入退款申请创建逻辑。
		if err := validateApplyRefundParams(params); err != nil {
			return result, err
		}

		result.ApplyRefund = &params
		return result, nil

	case "confirmRefund":
		// 确认动作必须明确指定退款申请，不能依赖“当前唯一申请”的隐式假设。
		var params ConfirmRefundParams

		// 解析申请 ID；空值会在执行器中被拦截，避免误确认。
		if err := json.Unmarshal([]byte(argumentsJSON), &params); err != nil {
			return result, fmt.Errorf("解析 confirmRefund 参数失败：%w", err)
		}
		result.ConfirmRefund = &params
		return result, nil

	case "cancelRefund":
		// 取消动作同样必须明确指定退款申请。
		var params CancelRefundParams
		if err := json.Unmarshal([]byte(argumentsJSON), &params); err != nil {
			return result, fmt.Errorf("解析 cancelRefund 参数失败：%w", err)
		}
		result.CancelRefund = &params
		return result, nil

	default:
		// 模型返回了未定义工具时直接失败，避免执行层误调用。
		return result, fmt.Errorf("未知工具：%s", toolName)
	}
}

// validateQueryOrderParams 只做 Day 4 的基础参数校验。
// 当前只要求订单号非空；订单是否存在由后续 Mock/真实订单服务检查。
func validateQueryOrderParams(params QueryOrderParams) error {
	// 订单号是查询订单的唯一必要条件，空白订单号不能进入 Mock 查询。
	if strings.TrimSpace(params.OrderID) == "" {
		return fmt.Errorf("queryOrder 参数校验失败：order_id 不能为空")
	}
	return nil
}

// validateApplyRefundParams 只做 Day 4 的基础参数校验。
// 这里不判断订单是否存在，也不执行退款；订单核验和退款执行属于 Day 5。
func validateApplyRefundParams(params ApplyRefundParams) error {
	// 订单号不能为空，否则无法定位退款对应的订单。
	if strings.TrimSpace(params.OrderID) == "" {
		return fmt.Errorf("applyRefund 参数校验失败：order_id 不能为空")
	}

	// 退款金额必须为正数；金额是否超过订单总额由后续订单服务校验。
	if params.Amount <= 0 {
		return fmt.Errorf("applyRefund 参数校验失败：amount 必须大于 0")
	}

	// 退款原因不能为空，便于售后记录和审计。
	if strings.TrimSpace(params.Reason) == "" {
		return fmt.Errorf("applyRefund 参数校验失败：reason 不能为空")
	}
	return nil
}
