// 本文件承载退款领域模型和领域错误。
//
// 阶段 1 先把“退款申请是什么、状态有哪些、哪些错误属于业务规则”从 JSON 仓储中拆出来。
// 后续可以把这些类型迁移到 internal/domain/refund，工具层只依赖领域接口。
package tool

import (
	"errors"
	"time"
)

// DefaultRefundStorePath 是本地 JSON 存储文件的默认位置。
//
// 数据目录放在项目根目录下的 data 中，和代码、知识库文件分开。
const DefaultRefundStorePath = "data/refund_applications.json"

// DefaultConfirmationTTL 是待确认退款申请的默认有效期。
const DefaultConfirmationTTL = 10 * time.Minute

// PendingStatusWaiting 表示等待用户确认。
const PendingStatusWaiting = "waiting_confirmation"

// PendingStatusConfirmed 表示用户已经确认，等待执行。
const PendingStatusConfirmed = "confirmed"

// PendingStatusExecuted 表示退款已经执行成功。
const PendingStatusExecuted = "executed"

// PendingStatusCancelled 表示用户取消了申请。
const PendingStatusCancelled = "cancelled"

// PendingStatusExpired 表示申请超过有效期。
const PendingStatusExpired = "expired"

// ErrRefundStoreNil 表示退款申请仓储对象为空。
var ErrRefundStoreNil = errors.New("退款申请仓储为空")

// ErrRefundApplicationNotFound 表示按申请 ID 没有找到退款申请。
var ErrRefundApplicationNotFound = errors.New("未找到退款申请")

// ErrPendingExists 表示同一订单已经存在未结束的退款申请。
var ErrPendingExists = errors.New("已存在待确认退款申请")

// ErrAlreadyExecuted 表示申请已经执行完成。
var ErrAlreadyExecuted = errors.New("退款申请已经执行完成")

// ErrAlreadyCancelled 表示申请已经取消。
var ErrAlreadyCancelled = errors.New("退款申请已经取消")

// ErrPendingExpired 表示申请已经过期。
var ErrPendingExpired = errors.New("退款申请已过期")

// ErrMissingApplicationID 表示按钮动作没有携带退款申请 ID。
var ErrMissingApplicationID = errors.New("动作缺少 application_id")

// RefundRequest 是创建退款申请时由模型或工具调用提供的业务参数。
type RefundRequest struct {
	OrderID string  `json:"order_id"` // 要退款的订单号
	Amount  float64 `json:"amount"`   // 退款金额
	Reason  string  `json:"reason"`   // 退款原因
}

// RefundApplication 是一条退款申请的完整持久化记录。
//
// 它既保存用户确认前的业务参数，也保存状态迁移、退款渠道结果和时间戳。
// 后续数据库表可以直接对应这些字段。
type RefundApplication struct {
	ApplicationID  string        `json:"application_id"`
	IdempotencyKey string        `json:"idempotency_key"`
	Request        RefundRequest `json:"request"`
	Status         string        `json:"status"`
	CreatedAt      time.Time     `json:"created_at"`
	ExpiresAt      time.Time     `json:"expires_at"`
	ConfirmedAt    *time.Time    `json:"confirmed_at,omitempty"`
	CancelledAt    *time.Time    `json:"cancelled_at,omitempty"`
	ExecutedAt     *time.Time    `json:"executed_at,omitempty"`
	RefundID       string        `json:"refund_id,omitempty"`
	Message        string        `json:"message,omitempty"`
}
