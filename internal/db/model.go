// Package db 定义本地持久化模型、通用 JSON 存储和数据访问接口。
//
// 这里只负责数据结构、文件读写和基础 CRUD，不包含退款确认、取消、
// 过期判断、重复申请拦截等业务规则——那些都在 service 包里。
// 分层的意义：换存储介质（JSON 换数据库）时只改这个包，业务规则不动。
package db

import (
	// errors 定义持久化层的哨兵错误，供上层用 errors.Is 判断。
	"errors"
	// time 表示创建、过期、确认、取消、执行这些时间点。
	"time"
)

const (
	// DefaultRefundStorePath 是退款申请的默认落盘文件。
	// 和会话历史分文件存放，两者写入频率和体积差异很大，混在一起会互相拖慢。
	DefaultRefundStorePath = "data/refund_applications.json"

	// DefaultRefundTTL 是退款申请的有效期。
	// 10 分钟是刻意设短的：申请单挂太久会一直挡住同一订单的新申请，
	// 也会让“用户当时确认的是这个金额”这件事失去时效性。
	DefaultRefundTTL = 10 * time.Minute

	// RefundStatusWaiting 表示申请已创建，正在等用户明确确认。
	// 这是唯一可以确认或取消的状态。
	RefundStatusWaiting = "waiting_confirmation"
	// RefundStatusConfirmed 表示用户已确认，等待执行退款。
	RefundStatusConfirmed = "confirmed"
	// RefundStatusExecuted 表示退款已执行，是终态。
	RefundStatusExecuted = "executed"
	// RefundStatusCancelled 表示用户取消了申请，是终态。
	RefundStatusCancelled = "cancelled"
	// RefundStatusExpired 表示申请超过有效期自动作废，是终态。
	RefundStatusExpired = "expired"
)

var (
	// ErrStoreNil 表示存储对象为空，属于装配问题。
	ErrStoreNil = errors.New("存储对象为空")
	// ErrRefundNotFound 表示按条件没查到申请单，通常是正常业务情况而非故障。
	ErrRefundNotFound = errors.New("未找到退款申请")
	// ErrRefundIDRequired 表示缺少申请单号。
	ErrRefundIDRequired = errors.New("application_id 不能为空")
	// ErrRefundDataInvalid 表示记录缺关键字段，落库前校验用。
	ErrRefundDataInvalid = errors.New("退款申请数据不完整")
)

// RefundRequest 是创建退款申请时固化的请求参数。
//
// “固化”是关键：申请单里存的是当时的订单号、金额、原因，
// 之后订单数据变了也不影响这张单据的原始内容，审计时才对得上。
type RefundRequest struct {
	// OrderID 是原订单号。
	OrderID string `json:"order_id"`
	// Amount 是申请退款金额，单位元。
	Amount float64 `json:"amount"`
	// Reason 是用户给出的退款原因。
	Reason string `json:"reason"`
}

// RefundApplication 是退款申请的持久化记录。
//
// 三个时间指针字段（确认、取消、执行）用指针而不是值，
// 是为了区分“还没发生”和“发生在时间零点”：零值时间无法表达前者。
type RefundApplication struct {
	// ApplicationID 是申请单号，业务主键。
	ApplicationID string `json:"application_id"`
	// IdempotencyKey 是幂等键，用于防止同一笔申请被重复创建。
	IdempotencyKey string `json:"idempotency_key"`
	// Request 是固化的原始请求参数。
	Request RefundRequest `json:"request"`
	// Status 是状态机当前状态，取值见上面的常量。
	Status string `json:"status"`
	// CreatedAt 是创建时间，过期时间的计算基准。
	CreatedAt time.Time `json:"created_at"`
	// ExpiresAt 是过期时间，创建时间加有效期。
	ExpiresAt time.Time `json:"expires_at"`
	// ConfirmedAt 是用户确认时间，未确认时为 nil。
	ConfirmedAt *time.Time `json:"confirmed_at,omitempty"`
	// CancelledAt 是取消时间，未取消时为 nil。
	CancelledAt *time.Time `json:"cancelled_at,omitempty"`
	// ExecutedAt 是执行完成时间，未执行时为 nil。
	ExecutedAt *time.Time `json:"executed_at,omitempty"`
	// RefundID 是执行后生成的退款单号，未执行时为空。
	RefundID string `json:"refund_id,omitempty"`
	// Message 是给用户看的说明文案。
	Message string `json:"message,omitempty"`
}
