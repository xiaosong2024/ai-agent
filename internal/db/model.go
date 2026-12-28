// Package db 定义本地持久化模型、通用 JSON 存储和数据访问接口。
//
// 这里只负责数据结构、文件读写和基础 CRUD，不包含退款确认、取消、
// 过期判断、重复申请拦截等业务规则。
package db

import (
	"errors"
	"time"
)

const (
	DefaultRefundStorePath = "data/refund_applications.json"
	DefaultRefundTTL       = 10 * time.Minute

	RefundStatusWaiting   = "waiting_confirmation"
	RefundStatusConfirmed = "confirmed"
	RefundStatusExecuted  = "executed"
	RefundStatusCancelled = "cancelled"
	RefundStatusExpired   = "expired"
)

var (
	ErrStoreNil             = errors.New("存储对象为空")
	ErrRefundNotFound       = errors.New("未找到退款申请")
	ErrRefundIDRequired     = errors.New("application_id 不能为空")
	ErrRefundDataInvalid     = errors.New("退款申请数据不完整")
)

// RefundRequest 是创建退款申请时固化的请求参数。
type RefundRequest struct {
	OrderID string  `json:"order_id"`
	Amount  float64 `json:"amount"`
	Reason  string  `json:"reason"`
}

// RefundApplication 是退款申请的持久化记录。
type RefundApplication struct {
	ApplicationID  string         `json:"application_id"`
	IdempotencyKey string         `json:"idempotency_key"`
	Request        RefundRequest  `json:"request"`
	Status         string         `json:"status"`
	CreatedAt      time.Time      `json:"created_at"`
	ExpiresAt      time.Time      `json:"expires_at"`
	ConfirmedAt    *time.Time     `json:"confirmed_at,omitempty"`
	CancelledAt    *time.Time     `json:"cancelled_at,omitempty"`
	ExecutedAt     *time.Time     `json:"executed_at,omitempty"`
	RefundID       string         `json:"refund_id,omitempty"`
	Message        string         `json:"message,omitempty"`
}
