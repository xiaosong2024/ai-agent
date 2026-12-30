package agent

import (
	// context 让退款等下游操作能响应超时和取消。
	"context"
	// errors 用于识别哨兵错误，把状态类错误翻译成人话。
	"errors"
	// fmt 构造参数校验错误。
	"fmt"

	// service 提供退款状态机和业务错误。
	"ai-agent/internal/service"
)

// ActionResult 是结构化动作的执行结果。
// 它和文本回答是两条不同的出口：动作走确定性代码，文本走模型。
type ActionResult struct {
	// OK 表示业务是否成功；失败时也用正常返回，不向上抛 err。
	OK bool `json:"ok"`
	// Action 是本次执行的动作类型，便于前端区分展示。
	Action string `json:"action"`
	// Message 是给人看的结果说明。
	Message string `json:"message"`
	// Data 是业务对象，例如退款申请详情，可为空。
	Data any `json:"data,omitempty"`
}

// ActionHandler 处理用户确认、取消等结构化动作。
// 这类动作不能交给模型自由发挥：涉及资金，必须走确定性代码。
type ActionHandler struct {
	// refunds 是退款服务，动作最终都落到它上面。
	refunds *service.RefundService
}

// NewActionHandler 创建动作处理器。
func NewActionHandler(refunds *service.RefundService) *ActionHandler {
	return &ActionHandler{refunds: refunds}
}

// Handle 分发结构化动作。
// 业务失败（过期、已取消等）返回 OK=false 的结果而不是 error，
// 因为它们是预期的业务状态，不是程序异常；只有入参错、服务未初始化才返回 error。
func (h *ActionHandler) Handle(ctx context.Context, input UserInput) (ActionResult, error) {
	// 类型不匹配说明调用方把文本输入错投到动作通道，直接拒绝。
	if input.Type != InputTypeAction {
		return ActionResult{}, fmt.Errorf("非动作输入不能进入动作处理器")
	}
	// 服务没装配好时不能继续，否则后面会空指针。
	// 这里两个判断用 || 连接并让 h 在前：h 为 nil 时短路，就不会去取 h.refunds，
	// 因此这个判断本身不会 panic。
	if h == nil || h.refunds == nil {
		return ActionResult{}, fmt.Errorf("退款服务未初始化")
	}

	// 按动作类型分发；ctx 目前没往下传，留给后续接入可取消的下游调用。
	switch input.Action {
	case ActionConfirmRefund:
		// 确认并执行：内部会做状态校验、调用退款、落库。
		result, err := h.refunds.ConfirmAndExecute(input.ApplicationID)
		if err != nil {
			// 业务错误统一翻译成用户能看懂的话，不把 Go 错误原文抛给用户。
			return h.failure(input.Action, err), nil
		}
		return ActionResult{
			OK:      true,
			Action:  string(input.Action),
			Message: result.Message,
			Data:    result,
		}, nil

	case ActionCancelRefund:
		// 取消只改状态，不动资金，所以比确认执行轻。
		app, err := h.refunds.CancelApplication(input.ApplicationID)
		if err != nil {
			return h.failure(input.Action, err), nil
		}
		return ActionResult{
			OK:      true,
			Action:  string(input.Action),
			Message: "退款申请已取消。",
			Data:    app,
		}, nil

	default:
		// 未知动作属于调用方错误，不是业务状态，所以返回 error。
		return ActionResult{}, fmt.Errorf("未知动作：%s", input.Action)
	}
}

// failure 把退款服务的哨兵错误翻译成面向用户的话术。
// 未命中的错误保留原始信息，方便排查预期外的故障。
func (h *ActionHandler) failure(action ActionType, err error) ActionResult {
	// 默认用原始错误文本。
	message := err.Error()
	// 申请过期：用户需要重新发起。
	if errors.Is(err, service.ErrPendingExpired) {
		message = "退款申请已过期，请重新发起。"
	}
	// 重复取消：告知已经取消，不必再操作。
	if errors.Is(err, service.ErrAlreadyCancelled) {
		message = "该退款申请已经取消。"
	}
	// 重复执行：告知已经完成，避免用户以为没生效而反复点。
	if errors.Is(err, service.ErrAlreadyExecuted) {
		message = "该退款申请已经执行完成。"
	}
	return ActionResult{
		OK:      false,
		Action:  string(action),
		Message: message,
	}
}
