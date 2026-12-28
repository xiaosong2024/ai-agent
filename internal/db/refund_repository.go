package db

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

type refundFile struct {
	Version      int                  `json:"version"`
	Applications []RefundApplication `json:"applications"`
}

// RefundRepository 负责退款申请的基础数据访问。
//
// 它只提供创建、查询、更新等持久化能力；
// 是否允许确认、取消、过期、重复创建等规则由 tool 层判断。
type RefundRepository struct {
	store *JSONStore
}

// NewRefundRepository 创建退款申请 Repository。
func NewRefundRepository(filePath string) *RefundRepository {
	return &RefundRepository{store: NewJSONStore(filePath)}
}

// NewDefaultRefundRepository 使用默认 JSON 文件创建 Repository。
func NewDefaultRefundRepository() *RefundRepository {
	return NewRefundRepository(DefaultRefundStorePath)
}

// Create 校验基础字段并追加一条退款申请。
//
// 这里只做数据完整性校验，不判断订单是否可退款、是否重复申请等业务规则。
func (r *RefundRepository) Create(app RefundApplication) error {
	if r == nil || r.store == nil {
		return ErrStoreNil
	}
	if err := validateRefundApplication(app); err != nil {
		return err
	}

	return r.store.Mutate(&refundFile{Version: 1, Applications: []RefundApplication{}}, func(raw any) (any, error) {
		records := normalizeRefundFile(raw)
		records.Applications = append(records.Applications, app)
		SortRefundApplications(records.Applications)
		return records, nil
	})
}

// GetByID 按申请 ID 查询退款申请。
func (r *RefundRepository) GetByID(applicationID string) (*RefundApplication, error) {
	if r == nil || r.store == nil {
		return nil, ErrStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrRefundIDRequired
	}

	var records refundFile
	if err := r.store.Read(refundFile{Version: 1, Applications: []RefundApplication{}}, &records); err != nil {
		return nil, err
	}

	for i := range records.Applications {
		if records.Applications[i].ApplicationID == applicationID {
			app := records.Applications[i]
			return &app, nil
		}
	}
	return nil, ErrRefundNotFound
}

// Update 按申请 ID 整体更新一条退款申请。
func (r *RefundRepository) Update(app RefundApplication) error {
	if r == nil || r.store == nil {
		return ErrStoreNil
	}
	if strings.TrimSpace(app.ApplicationID) == "" {
		return ErrRefundIDRequired
	}

	return r.store.Mutate(&refundFile{Version: 1, Applications: []RefundApplication{}}, func(raw any) (any, error) {
		records := normalizeRefundFile(raw)
		index := -1
		for i := range records.Applications {
			if records.Applications[i].ApplicationID == app.ApplicationID {
				index = i
				break
			}
		}
		if index < 0 {
			return nil, ErrRefundNotFound
		}
		records.Applications[index] = app
		SortRefundApplications(records.Applications)
		return records, nil
	})
}

// FindByOrderID 返回指定订单的全部退款申请。
func (r *RefundRepository) FindByOrderID(orderID string) ([]RefundApplication, error) {
	if r == nil || r.store == nil {
		return nil, ErrStoreNil
	}
	if strings.TrimSpace(orderID) == "" {
		return nil, ErrRefundIDRequired
	}

	var records refundFile
	if err := r.store.Read(refundFile{Version: 1, Applications: []RefundApplication{}}, &records); err != nil {
		return nil, err
	}

	result := make([]RefundApplication, 0)
	for _, app := range records.Applications {
		if app.Request.OrderID == orderID {
			result = append(result, app)
		}
	}
	return result, nil
}

// normalizeRefundFile 把 Mutate 传入的原始数据还原成退款文件结构。
//
// Mutate 传入的是调用方提供的指针，因此这里必须同时兼容值和指针，
// 否则类型断言失败会把已有申请全部丢掉。
func normalizeRefundFile(raw any) refundFile {
	var records refundFile
	switch value := raw.(type) {
	case refundFile:
		records = value
	case *refundFile:
		if value == nil {
			return refundFile{Version: 1, Applications: []RefundApplication{}}
		}
		records = *value
	default:
		return refundFile{Version: 1, Applications: []RefundApplication{}}
	}

	if records.Version == 0 {
		records.Version = 1
	}
	if records.Applications == nil {
		records.Applications = []RefundApplication{}
	}
	return records
}

func validateRefundApplication(app RefundApplication) error {
	if strings.TrimSpace(app.ApplicationID) == "" {
		return fmt.Errorf("%w：application_id 不能为空", ErrRefundDataInvalid)
	}
	if strings.TrimSpace(app.IdempotencyKey) == "" {
		return fmt.Errorf("%w：idempotency_key 不能为空", ErrRefundDataInvalid)
	}
	if strings.TrimSpace(app.Request.OrderID) == "" {
		return fmt.Errorf("%w：order_id 不能为空", ErrRefundDataInvalid)
	}
	if app.Request.Amount <= 0 {
		return fmt.Errorf("%w：amount 必须大于 0", ErrRefundDataInvalid)
	}
	if strings.TrimSpace(app.Request.Reason) == "" {
		return fmt.Errorf("%w：reason 不能为空", ErrRefundDataInvalid)
	}
	return nil
}

// EnsureTime 是工具层构造申请时可复用的时间辅助函数。
func EnsureTime(value, fallback time.Time) time.Time {
	if value.IsZero() {
		return fallback
	}
	return value
}

// IsActiveStatus 判断状态是否仍处于等待确认或已确认。
//
// 这是数据状态判断，供工具层做重复申请检查；Repository 本身不据此拦截。
func IsActiveStatus(status string) bool {
	return status == RefundStatusWaiting || status == RefundStatusConfirmed
}

// IsExpired 判断申请是否已过期。
func IsExpired(app RefundApplication, now time.Time) bool {
	return !app.ExpiresAt.IsZero() && now.After(app.ExpiresAt)
}

// ErrInvalidStatus 是工具层状态机错误，保留在 db 包仅用于统一错误判断。
var ErrInvalidStatus = errors.New("当前退款申请状态不允许执行该操作")
