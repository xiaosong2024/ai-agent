package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"ai-agent/internal/db"
	"ai-agent/internal/service"
	"ai-agent/internal/tool"
)

// ApplyRefundParams 是 applyRefund 工具参数。
type ApplyRefundParams struct {
	OrderID string  `json:"order_id"`
	Amount  float64 `json:"amount"`
	Reason  string  `json:"reason"`
}

// ApplyRefundResponse 是创建退款申请后返回给模型的结构化结果。
type ApplyRefundResponse struct {
	OK                   bool      `json:"ok"`
	Status               string    `json:"status"`
	ApplicationID        string    `json:"application_id"`
	IdempotencyKey       string    `json:"idempotency_key"`
	OrderID              string    `json:"order_id"`
	Amount               float64   `json:"amount"`
	Reason               string    `json:"reason"`
	ExpiresAt            time.Time `json:"expires_at"`
	RequiresConfirmation bool      `json:"requires_confirmation"`
	Message              string    `json:"message"`
}

// ApplyRefundTool 创建待确认退款申请。
type ApplyRefundTool struct {
	refunds *service.RefundService
}

// NewApplyRefundTool 创建退款申请工具。
func NewApplyRefundTool(refunds *service.RefundService) *ApplyRefundTool {
	return &ApplyRefundTool{refunds: refunds}
}

func (t *ApplyRefundTool) Name() string { return "applyRefund" }

func (t *ApplyRefundTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "创建退款待确认申请。该工具不会直接执行退款；创建成功后必须向用户展示订单号、金额和原因，等待用户明确确认。等待确认期间不要重复调用本工具。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				"order_id": {Type: "string", Description: "要退款的订单号，例如 S0123。"},
				"amount":   {Type: "number", Description: "退款金额，单位为人民币元。"},
				"reason":   {Type: "string", Description: "退款原因。"},
			},
			Required: []string{"order_id", "amount", "reason"},
		},
	}
}

func (t *ApplyRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	params, err := tool.ParseArguments[ApplyRefundParams](args)
	if err != nil {
		return nil, err
	}
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}

	app, err := t.refunds.CreateApplication(service.RefundRequest{
		OrderID: params.OrderID,
		Amount:  params.Amount,
		Reason:  params.Reason,
	})
	if err != nil {
		return nil, err
	}

	return ApplyRefundResponse{
		OK:                   true,
		Status:               app.Status,
		ApplicationID:        app.ApplicationID,
		IdempotencyKey:       app.IdempotencyKey,
		OrderID:              app.Request.OrderID,
		Amount:               app.Request.Amount,
		Reason:               app.Request.Reason,
		ExpiresAt:            app.ExpiresAt,
		RequiresConfirmation: true,
		Message:              "退款申请已创建。请向用户展示订单号、金额和原因，并等待用户明确确认；用户确认前不要执行退款。",
	}, nil
}

// ConfirmRefundParams 是 confirmRefund 工具参数。
type ConfirmRefundParams struct {
	ApplicationID string `json:"application_id"`
}

// ConfirmRefundTool 确认并执行退款。
type ConfirmRefundTool struct {
	refunds *service.RefundService
}

// NewConfirmRefundTool 创建确认退款工具。
func NewConfirmRefundTool(refunds *service.RefundService) *ConfirmRefundTool {
	return &ConfirmRefundTool{refunds: refunds}
}

func (t *ConfirmRefundTool) Name() string { return "confirmRefund" }

func (t *ConfirmRefundTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "用户已经通过明确的确认动作同意当前退款申请后，执行退款。普通自然语言中的模糊表达、犹豫或询问不能触发本工具；结构化按钮动作必须携带 application_id。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				"application_id": {Type: "string", Description: "退款申请 ID，来自创建申请时返回的 application_id。"},
			},
			Required: []string{"application_id"},
		},
	}
}

func (t *ConfirmRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	params, err := tool.ParseArguments[ConfirmRefundParams](args)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.ApplicationID) == "" {
		return nil, fmt.Errorf("confirmRefund 参数校验失败：application_id 不能为空")
	}
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}
	return t.refunds.ConfirmAndExecute(params.ApplicationID)
}

// CancelRefundParams 是 cancelRefund 工具参数。
type CancelRefundParams struct {
	ApplicationID string `json:"application_id"`
}

// CancelRefundTool 取消退款申请。
type CancelRefundTool struct {
	refunds *service.RefundService
}

// NewCancelRefundTool 创建取消退款工具。
func NewCancelRefundTool(refunds *service.RefundService) *CancelRefundTool {
	return &CancelRefundTool{refunds: refunds}
}

func (t *CancelRefundTool) Name() string { return "cancelRefund" }

func (t *CancelRefundTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "用户通过明确的取消动作取消当前退款申请时调用。取消后不能再执行该申请；结构化按钮动作必须携带 application_id。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				"application_id": {Type: "string", Description: "退款申请 ID，来自创建申请时返回的 application_id。"},
			},
			Required: []string{"application_id"},
		},
	}
}

func (t *CancelRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	params, err := tool.ParseArguments[CancelRefundParams](args)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.ApplicationID) == "" {
		return nil, fmt.Errorf("cancelRefund 参数校验失败：application_id 不能为空")
	}
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}

	app, err := t.refunds.CancelApplication(params.ApplicationID)
	if err != nil {
		return nil, err
	}

	return map[string]any{
		"ok":             true,
		"status":         db.RefundStatusCancelled,
		"application_id": app.ApplicationID,
		"message":        "退款申请已取消，不会执行退款。",
	}, nil
}
