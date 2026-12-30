package tools

import (
	// context 让退款操作能响应超时和取消。
	"context"
	// encoding/json 接收模型生成的原始参数。
	"encoding/json"
	// fmt 用于构造参数校验错误。
	"fmt"
	// strings 用于判断申请 ID 是否为空。
	"strings"
	// time 用于在返回结构里带上过期时间。
	"time"

	// db 提供退款状态常量。
	"ai-agent/internal/db"
	// service 提供退款业务服务。
	"ai-agent/internal/service"
	// tool 提供工具接口与参数解析辅助。
	"ai-agent/internal/tool"
)

// ApplyRefundParams 是 applyRefund 工具参数。
// 三个字段都必填：缺订单号没法定位，缺金额没法核算，缺原因没法审批。
type ApplyRefundParams struct {
	// OrderID 是要退款的订单号。
	OrderID string `json:"order_id"`
	// Amount 是退款金额，单位人民币元。用 float64 是因为模型给的就是小数。
	Amount float64 `json:"amount"`
	// Reason 是退款原因，会展示给用户确认，也是后续审批的依据。
	Reason string `json:"reason"`
}

// ApplyRefundResponse 是创建退款申请后返回给模型的结构化结果。
//
// 特意把所有关键信息都回传，而不是只给一个成功标志：
// 模型需要拿这些字段向用户复述，用户确认时看的也是它们。
type ApplyRefundResponse struct {
	// OK 表示申请创建成功（不是退款成功）。
	OK bool `json:"ok"`
	// Status 是申请单的当前状态，通常是待确认。
	Status string `json:"status"`
	// ApplicationID 是申请单号，确认或取消时都要用。
	ApplicationID string `json:"application_id"`
	// IdempotencyKey 是幂等键，用于防止重复创建同一笔申请。
	IdempotencyKey string `json:"idempotency_key"`
	// OrderID 回显订单号，便于模型核对有没有说错。
	OrderID string `json:"order_id"`
	// Amount 回显金额。
	Amount float64 `json:"amount"`
	// Reason 回显原因。
	Reason string `json:"reason"`
	// ExpiresAt 是申请单的过期时间，过期后再确认会被拒绝。
	ExpiresAt time.Time `json:"expires_at"`
	// RequiresConfirmation 固定为 true，提醒模型这不是最终动作。
	RequiresConfirmation bool `json:"requires_confirmation"`
	// Message 是给模型的操作指引：该向用户说什么、下一步该等什么。
	Message string `json:"message"`
}

// ApplyRefundTool 创建待确认退款申请。
// 注意它只创建申请，不执行退款——真正退款在 confirmRefund 里。
// 这个拆分是资金安全的核心：创建和确认必须由两个不同的动作触发。
type ApplyRefundTool struct {
	// refunds 是退款业务服务，所有状态流转都在它里面完成。
	refunds *service.RefundService
}

// NewApplyRefundTool 创建退款申请工具。
// 这里不兜底空服务，因为退款服务缺失属于装配错误，应该在调用时明确报错，
// 而不是悄悄创建一个没有持久化的服务把数据丢了。
func NewApplyRefundTool(refunds *service.RefundService) *ApplyRefundTool {
	return &ApplyRefundTool{refunds: refunds}
}

// Name 返回工具名。
func (t *ApplyRefundTool) Name() string { return "applyRefund" }

// Schema 声明工具定义。
// 描述里反复强调“不会直接退款”“必须等用户确认”，
// 因为模型很容易把“申请”理解成“已经退了”，从而对用户说出错误结论。
func (t *ApplyRefundTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "创建退款待确认申请。该工具不会直接执行退款；创建成功后必须向用户展示订单号、金额和原因，等待用户明确确认。等待确认期间不要重复调用本工具。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				// 给出示例订单号，提高模型生成合法值的概率。
				"order_id": {Type: "string", Description: "要退款的订单号，例如 S0123。"},
				// 明确单位，避免模型把“5”理解成 5 分钱。
				"amount": {Type: "number", Description: "退款金额，单位为人民币元。"},
				// 原因会展示给用户，所以要模型用自然语言描述，而不是代号。
				"reason": {Type: "string", Description: "退款原因。"},
			},
			// 三项全必填：少任何一项都不该创建申请。
			Required: []string{"order_id", "amount", "reason"},
		},
	}
}

// Execute 创建退款申请。
//
// 它只做一件事：把参数转成业务请求，交给退款服务创建申请单，再把结果结构化成模型能读的 JSON。
func (t *ApplyRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	// 解析参数。金额传字符串会在这里失败，错误会回给模型让它改正。
	params, err := tool.ParseArguments[ApplyRefundParams](args)
	if err != nil {
		return nil, err
	}
	// 服务为空说明装配有问题，直接报错而不是兜底新建：
	// 新建一个没有持久化的服务会让申请单丢失，比报错危险得多。
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}

	// 创建申请单。金额校验、订单存在性、幂等去重都在服务层完成。
	app, err := t.refunds.CreateApplication(service.RefundRequest{
		OrderID: params.OrderID,
		Amount:  params.Amount,
		Reason:  params.Reason,
	})
	// 业务校验失败（订单不存在、金额超限、重复申请）统一在这里返回。
	if err != nil {
		return nil, err
	}

	// 把申请单转成给模型看的结构。
	// RequiresConfirmation 固定 true，配合 Message 一起约束模型的行为。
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
	// ApplicationID 是申请单号，必须来自创建申请时的返回值。
	ApplicationID string `json:"application_id"`
}

// ConfirmRefundTool 确认并执行退款。
// 这是整套工具里唯一真正动钱的操作，所以对触发条件的要求最严。
type ConfirmRefundTool struct {
	refunds *service.RefundService
}

// NewConfirmRefundTool 创建确认退款工具。
func NewConfirmRefundTool(refunds *service.RefundService) *ConfirmRefundTool {
	return &ConfirmRefundTool{refunds: refunds}
}

// Name 返回工具名。
func (t *ConfirmRefundTool) Name() string { return "confirmRefund" }

// Schema 声明工具定义。
// 描述重点在“什么不算确认”：模糊表达、犹豫、询问都不行，
// 必须是用户明确的确认动作，且要带上申请单号。
func (t *ConfirmRefundTool) Schema() tool.FunctionSpec {
	return tool.FunctionSpec{
		Name:        t.Name(),
		Description: "用户已经通过明确的确认动作同意当前退款申请后，执行退款。普通自然语言中的模糊表达、犹豫或询问不能触发本工具；结构化按钮动作必须携带 application_id。",
		Parameters: tool.ParameterSchema{
			Type: "object",
			Properties: map[string]tool.Property{
				// 明确来源，防止模型自己编一个申请单号。
				"application_id": {Type: "string", Description: "退款申请 ID，来自创建申请时返回的 application_id。"},
			},
			Required: []string{"application_id"},
		},
	}
}

// Execute 执行退款。
func (t *ConfirmRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	// 解析参数。
	params, err := tool.ParseArguments[ConfirmRefundParams](args)
	if err != nil {
		return nil, err
	}
	// 空申请单号挡掉：否则会查不到单据，错误信息也不清不楚。
	if strings.TrimSpace(params.ApplicationID) == "" {
		return nil, fmt.Errorf("confirmRefund 参数校验失败：application_id 不能为空")
	}
	// 服务为空同样是装配错误。
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}
	// 交给服务层做真正执行：状态校验、是否过期、是否已执行都在那里判断。
	return t.refunds.ConfirmAndExecute(params.ApplicationID)
}

// CancelRefundParams 是 cancelRefund 工具参数。
type CancelRefundParams struct {
	// ApplicationID 是申请单号。
	ApplicationID string `json:"application_id"`
}

// CancelRefundTool 取消退款申请。
// 取消是安全的逆向操作：已经选错了还能收回来，所以对触发条件比确认宽松。
type CancelRefundTool struct {
	refunds *service.RefundService
}

// NewCancelRefundTool 创建取消退款工具。
func NewCancelRefundTool(refunds *service.RefundService) *CancelRefundTool {
	return &CancelRefundTool{refunds: refunds}
}

// Name 返回工具名。
func (t *CancelRefundTool) Name() string { return "cancelRefund" }

// Schema 声明工具定义。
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

// Execute 取消退款申请。
func (t *CancelRefundTool) Execute(ctx context.Context, args json.RawMessage) (any, error) {
	// 解析参数。
	params, err := tool.ParseArguments[CancelRefundParams](args)
	if err != nil {
		return nil, err
	}
	// 空申请单号直接拒绝。
	if strings.TrimSpace(params.ApplicationID) == "" {
		return nil, fmt.Errorf("cancelRefund 参数校验失败：application_id 不能为空")
	}
	// 服务缺失属于装配错误。
	if t.refunds == nil {
		return nil, fmt.Errorf("退款服务未初始化")
	}

	// 执行取消。服务层会校验状态，已执行的申请不能取消。
	app, err := t.refunds.CancelApplication(params.ApplicationID)
	if err != nil {
		return nil, err
	}

	// 这里用 map 而不是专用结构体：返回字段少且只在取消场景用，
	// 定义一个只出现一次的结构体反而增加阅读成本。
	return map[string]any{
		"ok":             true,
		"status":         db.RefundStatusCancelled,
		"application_id": app.ApplicationID,
		"message":        "退款申请已取消，不会执行退款。",
	}, nil
}
