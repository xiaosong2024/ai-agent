package agent

import (
	"context"
	"errors"
	"fmt"

	"ai-agent/internal/service"
)

// ActionResult 是结构化动作的执行结果。
type ActionResult struct {
	OK      bool   `json:"ok"`
	Action  string `json:"action"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// ActionHandler 处理用户确认、取消等结构化动作。
type ActionHandler struct {
	refunds *service.RefundService
}

// NewActionHandler 创建动作处理器。
func NewActionHandler(refunds *service.RefundService) *ActionHandler {
	return &ActionHandler{refunds: refunds}
}

// Handle 分发结构化动作。
func (h *ActionHandler) Handle(ctx context.Context, input UserInput) (ActionResult, error) {
	if input.Type != InputTypeAction {
		return ActionResult{}, fmt.Errorf("非动作输入不能进入动作处理器")
	}
	if h == nil || h.refunds == nil {
		return ActionResult{}, fmt.Errorf("退款服务未初始化")
	}

	switch input.Action {
	case ActionConfirmRefund:
		result, err := h.refunds.ConfirmAndExecute(input.ApplicationID)
		if err != nil {
			return h.failure(input.Action, err), nil
		}
		return ActionResult{
			OK:      true,
			Action:  string(input.Action),
			Message: result.Message,
			Data:    result,
		}, nil

	case ActionCancelRefund:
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
		return ActionResult{}, fmt.Errorf("未知动作：%s", input.Action)
	}
}

func (h *ActionHandler) failure(action ActionType, err error) ActionResult {
	message := err.Error()
	if errors.Is(err, service.ErrPendingExpired) {
		message = "退款申请已过期，请重新发起。"
	}
	if errors.Is(err, service.ErrAlreadyCancelled) {
		message = "该退款申请已经取消。"
	}
	if errors.Is(err, service.ErrAlreadyExecuted) {
		message = "该退款申请已经执行完成。"
	}
	return ActionResult{
		OK:      false,
		Action:  string(action),
		Message: message,
	}
}
