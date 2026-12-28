package service

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"ai-agent/internal/db"
)

var (
	ErrRefundStoreNil          = errors.New("退款申请存储为空")
	ErrPendingExists           = errors.New("已存在待确认退款申请")
	ErrAlreadyExecuted         = errors.New("退款申请已经执行完成")
	ErrAlreadyCancelled        = errors.New("退款申请已经取消")
	ErrPendingExpired          = errors.New("退款申请已过期")
	ErrMissingApplicationID    = errors.New("动作缺少 application_id")
)

// RefundRequest 是创建退款申请的输入。
type RefundRequest = db.RefundRequest

// RefundApplication 是退款申请持久化模型。
type RefundApplication = db.RefundApplication

// RefundResult 是退款受理结果。
type RefundResult struct {
	RefundID string  `json:"refund_id"`
	OrderID  string  `json:"order_id"`
	Amount   float64 `json:"amount"`
	Status   string  `json:"status"`
	Message  string  `json:"message"`
}

// RefundService 承载退款申请的创建、确认、取消、执行和失败恢复流程。
type RefundService struct {
	repo  *db.RefundRepository
	order *OrderService
	now   func() time.Time
}

// NewRefundService 创建退款服务。
func NewRefundService(repo *db.RefundRepository, order *OrderService) *RefundService {
	if repo == nil {
		repo = db.NewDefaultRefundRepository()
	}
	if order == nil {
		order = NewOrderService()
	}
	return &RefundService{repo: repo, order: order, now: time.Now}
}

// CreateApplication 创建待确认退款申请。
func (s *RefundService) CreateApplication(req RefundRequest) (RefundApplication, error) {
	if s == nil || s.repo == nil {
		return RefundApplication{}, ErrRefundStoreNil
	}
	if strings.TrimSpace(req.OrderID) == "" {
		return RefundApplication{}, fmt.Errorf("order_id 不能为空")
	}
	if req.Amount <= 0 {
		return RefundApplication{}, fmt.Errorf("退款金额必须大于 0")
	}
	if strings.TrimSpace(req.Reason) == "" {
		return RefundApplication{}, fmt.Errorf("退款原因不能为空")
	}

	order, err := s.order.GetByID(req.OrderID)
	if err != nil {
		return RefundApplication{}, err
	}
	if !order.Refundable {
		return RefundApplication{}, fmt.Errorf("订单 %s 当前不可退款：%s", req.OrderID, order.AfterSale)
	}
	if err := ValidateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundApplication{}, err
	}

	now := s.now()
	applicationID, err := newApplicationID()
	if err != nil {
		return RefundApplication{}, fmt.Errorf("生成退款申请 ID 失败：%w", err)
	}

	app := RefundApplication{
		ApplicationID:  applicationID,
		IdempotencyKey: "idem-" + strings.ToLower(applicationID),
		Request:        req,
		Status:         db.RefundStatusWaiting,
		CreatedAt:      now,
		ExpiresAt:      now.Add(db.DefaultRefundTTL),
		Message:        "退款申请已创建，等待用户明确确认",
	}

	existing, err := s.repo.FindByOrderID(req.OrderID)
	if err != nil && !errors.Is(err, db.ErrRefundNotFound) {
		return RefundApplication{}, err
	}
	for _, item := range existing {
		if db.IsActiveStatus(item.Status) && !db.IsExpired(item, now) {
			return RefundApplication{}, fmt.Errorf("%w：订单 %s 已有退款申请 %s 等待处理", ErrPendingExists, req.OrderID, item.ApplicationID)
		}
	}

	if err := s.repo.Create(app); err != nil {
		return RefundApplication{}, err
	}
	return app, nil
}

// ConfirmApplication 校验并把等待确认的申请迁移为已确认。
func (s *RefundService) ConfirmApplication(applicationID string) (*RefundApplication, error) {
	if s == nil || s.repo == nil {
		return nil, ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrMissingApplicationID
	}

	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return nil, err
	}
	now := s.now()

	if app.Status == db.RefundStatusExecuted {
		return app, ErrAlreadyExecuted
	}
	if app.Status == db.RefundStatusCancelled {
		return nil, ErrAlreadyCancelled
	}
	if app.Status != db.RefundStatusWaiting {
		return nil, fmt.Errorf("当前退款申请状态不允许确认：%s", app.Status)
	}
	if db.IsExpired(*app, now) {
		app.Status = db.RefundStatusExpired
		if updateErr := s.repo.Update(*app); updateErr != nil {
			return nil, updateErr
		}
		return nil, ErrPendingExpired
	}

	confirmedAt := now
	app.ConfirmedAt = &confirmedAt
	app.Status = db.RefundStatusConfirmed
	if err := s.repo.Update(*app); err != nil {
		return nil, err
	}
	return app, nil
}

// ExecuteConfirmed 执行已经确认的退款申请。
func (s *RefundService) ExecuteConfirmed(app RefundApplication) (RefundResult, error) {
	if app.Status != db.RefundStatusConfirmed {
		return RefundResult{}, fmt.Errorf("退款申请尚未确认，当前状态：%s", app.Status)
	}
	if db.IsExpired(app, s.now()) {
		return RefundResult{}, ErrPendingExpired
	}

	req := app.Request
	order, err := s.order.GetByID(req.OrderID)
	if err != nil {
		return RefundResult{}, err
	}
	if !order.Refundable {
		return RefundResult{}, fmt.Errorf("订单 %s 当前已不可退款：%s", req.OrderID, order.AfterSale)
	}
	if err := ValidateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundResult{}, err
	}

	refundID, err := newRefundID()
	if err != nil {
		return RefundResult{}, fmt.Errorf("生成退款单号失败：%w", err)
	}
	return RefundResult{
		RefundID: refundID,
		OrderID:  req.OrderID,
		Amount:   req.Amount,
		Status:   "已受理",
		Message:  "退款申请已提交，预计 1-3 个工作日处理",
	}, nil
}

// MarkExecuted 标记退款已执行。
func (s *RefundService) MarkExecuted(applicationID, refundID, message string) error {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return err
	}
	if app.Status == db.RefundStatusExecuted {
		return ErrAlreadyExecuted
	}
	if app.Status != db.RefundStatusConfirmed {
		return fmt.Errorf("只有已确认的申请才能标记执行完成，当前状态：%s", app.Status)
	}

	executedAt := s.now()
	app.ExecutedAt = &executedAt
	app.RefundID = refundID
	app.Message = message
	app.Status = db.RefundStatusExecuted
	return s.repo.Update(*app)
}

// CancelApplication 取消等待确认的退款申请。
func (s *RefundService) CancelApplication(applicationID string) (*RefundApplication, error) {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return nil, err
	}
	if app.Status == db.RefundStatusExecuted {
		return nil, ErrAlreadyExecuted
	}
	if app.Status == db.RefundStatusCancelled {
		return app, ErrAlreadyCancelled
	}

	cancelledAt := s.now()
	app.CancelledAt = &cancelledAt
	app.Status = db.RefundStatusCancelled
	if err := s.repo.Update(*app); err != nil {
		return nil, err
	}
	return app, nil
}

// ReopenAfterFailure 在可重试的执行失败后恢复为等待确认。
func (s *RefundService) ReopenAfterFailure(applicationID string) error {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return err
	}
	if app.Status != db.RefundStatusConfirmed {
		return fmt.Errorf("只有已确认但执行失败的申请可以重试，当前状态：%s", app.Status)
	}
	if db.IsExpired(*app, s.now()) {
		app.Status = db.RefundStatusExpired
		if updateErr := s.repo.Update(*app); updateErr != nil {
			return updateErr
		}
		return ErrPendingExpired
	}

	app.Status = db.RefundStatusWaiting
	app.ConfirmedAt = nil
	return s.repo.Update(*app)
}

// GetApplication 查询申请。
func (s *RefundService) GetApplication(applicationID string) (*RefundApplication, error) {
	return s.repo.GetByID(applicationID)
}

// ConfirmAndExecute 完成确认、执行退款和状态落库。
//
// 执行失败且错误可重试时，会把申请恢复为等待确认，避免用户重复发起。
func (s *RefundService) ConfirmAndExecute(applicationID string) (RefundResult, error) {
	app, err := s.ConfirmApplication(applicationID)
	if err != nil {
		return RefundResult{}, err
	}

	result, err := s.ExecuteConfirmed(*app)
	if err != nil {
		if IsRetryableExecutionError(err) {
			if reopenErr := s.ReopenAfterFailure(app.ApplicationID); reopenErr != nil {
				return RefundResult{}, fmt.Errorf("退款执行失败，且恢复申请状态失败：%w；原始错误：%v", reopenErr, err)
			}
		}
		return RefundResult{}, err
	}

	if err := s.MarkExecuted(app.ApplicationID, result.RefundID, result.Message); err != nil {
		return RefundResult{}, err
	}
	return result, nil
}

// SetNowForCompatibility 仅用于旧测试和旧入口注入固定时间。
func (s *RefundService) SetNowForCompatibility(now time.Time) {
	if s != nil {
		s.now = func() time.Time { return now }
	}
}

// IsRetryableExecutionError 判断执行失败是否可以恢复后重试。
func IsRetryableExecutionError(err error) bool {
	if errors.Is(err, ErrPendingExpired) || errors.Is(err, ErrAlreadyCancelled) || errors.Is(err, ErrAlreadyExecuted) {
		return false
	}
	return true
}

func newApplicationID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RA" + strings.ToUpper(hex.EncodeToString(b)), nil
}

func newRefundID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RF" + strings.ToUpper(hex.EncodeToString(b)), nil
}
