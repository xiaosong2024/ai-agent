// 本文件定义退款申请的持久化仓储。
//
// 当前学习阶段使用本地 JSON 文件保存退款申请，便于直接查看和重启后恢复。
// 真实业务中可以把 RefundStore 的实现替换成 MySQL、PostgreSQL 或 Redis，
// 上层 Agent Loop 和工具执行逻辑不需要感知具体存储介质。
package tool

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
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

// refundStoreFile 是 JSON 文件的顶层结构。
//
// 后续如果需要保存订单、客服会话、审计日志等不同实体，也可以拆成多个文件或多张表。
type refundStoreFile struct {
	Version      int                 `json:"version"`
	Applications []RefundApplication `json:"applications"`
}

// RefundStore 负责退款申请的查询、创建和状态迁移。
//
// 第一版使用进程内互斥锁保护文件读写，适合单机 Demo 和单元测试。
// 多实例部署时，需要把并发控制和事务下沉到数据库或分布式锁。
type RefundStore struct {
	mu       sync.RWMutex
	filePath string
}

// NewRefundStore 创建一个指向指定 JSON 文件的退款申请仓储。
//
// 构造时不会立即读取文件，只有第一次写入或查询时才加载，避免测试时强制依赖文件。
func NewRefundStore(filePath string) *RefundStore {
	// 未传路径时使用默认数据文件。
	if strings.TrimSpace(filePath) == "" {
		filePath = DefaultRefundStorePath
	}

	return &RefundStore{
		filePath: filePath,
	}
}

// NewDefaultRefundStore 使用默认路径创建仓储。
func NewDefaultRefundStore() *RefundStore {
	return NewRefundStore(DefaultRefundStorePath)
}

// CreateApplication 创建一条新的退款申请并写入 JSON 文件。
//
// 同一个订单如果已经存在等待确认或已确认但未执行的申请，会返回 ErrPendingExists，
// 防止模型在用户确认前重复创建退款单。
func (s *RefundStore) CreateApplication(app RefundApplication, now time.Time) error {
	// 仓储对象为空时不能写入。
	if s == nil {
		return ErrRefundStoreNil
	}

	// 先校验申请必填字段，避免不完整数据落盘。
	if strings.TrimSpace(app.ApplicationID) == "" {
		return errors.New("application_id 不能为空")
	}
	if strings.TrimSpace(app.IdempotencyKey) == "" {
		return errors.New("idempotency_key 不能为空")
	}
	if strings.TrimSpace(app.Request.OrderID) == "" {
		return errors.New("order_id 不能为空")
	}
	if app.Request.Amount <= 0 {
		return errors.New("amount 必须大于 0")
	}
	if strings.TrimSpace(app.Request.Reason) == "" {
		return errors.New("reason 不能为空")
	}

	// 写操作加锁，防止并发请求同时创建申请。
	s.mu.Lock()
	defer s.mu.Unlock()

	// 读取现有记录，检查同一订单是否已有未结束申请。
	records, err := s.loadLocked()
	if err != nil {
		return err
	}

	for _, existing := range records.Applications {
		// 同一订单存在活跃申请时，不允许再次创建。
		if existing.Request.OrderID == app.Request.OrderID && isActiveApplication(&existing, now) {
			return fmt.Errorf("%w：订单 %s 已有退款申请 %s 等待处理", ErrPendingExists, existing.Request.OrderID, existing.ApplicationID)
		}
	}

	// 服务端统一补全创建时间和初始状态，不信任外部传入的状态。
	// 过期时间允许测试或未来的业务规则显式指定；未指定时才使用默认 TTL。
	app.CreatedAt = now
	if app.ExpiresAt.IsZero() {
		app.ExpiresAt = now.Add(DefaultConfirmationTTL)
	}
	app.Status = PendingStatusWaiting

	// 追加新申请并持久化。
	records.Applications = append(records.Applications, app)
	return s.saveLocked(records)
}

// GetApplication 按申请 ID 查询退款申请。
//
// 返回的是副本，调用方不能直接修改仓储内部数据。
func (s *RefundStore) GetApplication(applicationID string) (*RefundApplication, error) {
	// 空仓储和空申请 ID 都不能查询。
	if s == nil {
		return nil, ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrMissingApplicationID
	}

	// 只读查询使用读锁。
	s.mu.RLock()
	defer s.mu.RUnlock()

	records, err := s.loadLocked()
	if err != nil {
		return nil, err
	}

	// 按申请 ID 精确匹配，不依赖当前对话或内存中的“唯一待确认单”。
	for i := range records.Applications {
		if records.Applications[i].ApplicationID == applicationID {
			copy := records.Applications[i]
			return &copy, nil
		}
	}

	return nil, ErrRefundApplicationNotFound
}

// ConfirmApplication 按申请 ID 执行“等待确认 -> 已确认”的状态迁移。
//
// 该方法只负责状态校验和持久化，不调用退款渠道。
// 真正退款由执行器在拿到已确认申请后完成。
func (s *RefundStore) ConfirmApplication(applicationID string, now time.Time) (*RefundApplication, error) {
	// 基础参数校验。
	if s == nil {
		return nil, ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrMissingApplicationID
	}

	// 状态迁移必须在写锁内完成，避免重复点击或并发请求同时确认。
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.loadLocked()
	if err != nil {
		return nil, err
	}

	index, app, err := findApplicationIndex(records, applicationID)
	if err != nil {
		return nil, err
	}

	// 已执行的申请返回当前副本和重复执行错误，便于上层做幂等处理。
	if app.Status == PendingStatusExecuted {
		copy := *app
		return &copy, ErrAlreadyExecuted
	}

	// 已取消的申请不能重新确认。
	if app.Status == PendingStatusCancelled {
		return nil, ErrAlreadyCancelled
	}

	// 只有等待确认状态可以迁移到已确认。
	if app.Status != PendingStatusWaiting {
		return nil, fmt.Errorf("当前退款申请状态不允许确认：%s", app.Status)
	}

	// 过期申请先落库为 expired，再返回过期错误。
	if !app.ExpiresAt.IsZero() && now.After(app.ExpiresAt) {
		app.Status = PendingStatusExpired
		records.Applications[index] = *app
		if saveErr := s.saveLocked(records); saveErr != nil {
			return nil, saveErr
		}
		return nil, ErrPendingExpired
	}

	// 记录确认时间并迁移状态。
	confirmedAt := now
	app.ConfirmedAt = &confirmedAt
	app.Status = PendingStatusConfirmed
	records.Applications[index] = *app

	// 持久化成功后返回副本。
	if err := s.saveLocked(records); err != nil {
		return nil, err
	}
	copy := *app
	return &copy, nil
}

// CancelApplication 按申请 ID 执行“等待确认 -> 已取消”的状态迁移。
func (s *RefundStore) CancelApplication(applicationID string, now time.Time) (*RefundApplication, error) {
	// 基础参数校验。
	if s == nil {
		return nil, ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrMissingApplicationID
	}

	// 取消操作同样需要写锁，防止并发状态覆盖。
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.loadLocked()
	if err != nil {
		return nil, err
	}

	index, app, err := findApplicationIndex(records, applicationID)
	if err != nil {
		return nil, err
	}

	// 已执行的退款不能取消。
	if app.Status == PendingStatusExecuted {
		return nil, ErrAlreadyExecuted
	}

	// 重复取消时返回当前副本和错误，保持幂等语义。
	if app.Status == PendingStatusCancelled {
		copy := *app
		return &copy, ErrAlreadyCancelled
	}

	// 记录取消时间并更新状态。
	cancelledAt := now
	app.CancelledAt = &cancelledAt
	app.Status = PendingStatusCancelled
	records.Applications[index] = *app

	if err := s.saveLocked(records); err != nil {
		return nil, err
	}

	copy := *app
	return &copy, nil
}

// MarkExecuted 在退款渠道受理成功后记录执行结果。
func (s *RefundStore) MarkExecuted(applicationID, refundID, message string, now time.Time) error {
	// 仓储和申请 ID 不能为空。
	if s == nil {
		return ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return ErrMissingApplicationID
	}

	// 执行结果写入需要加写锁。
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.loadLocked()
	if err != nil {
		return err
	}

	index, app, err := findApplicationIndex(records, applicationID)
	if err != nil {
		return err
	}

	// 已执行的申请重复标记时返回幂等错误。
	if app.Status == PendingStatusExecuted {
		return ErrAlreadyExecuted
	}

	// 只有已确认的申请才能标记执行完成。
	if app.Status != PendingStatusConfirmed {
		return fmt.Errorf("只有已确认的申请才能标记执行完成，当前状态：%s", app.Status)
	}

	// 写入退款单号、渠道说明和执行时间。
	executedAt := now
	app.ExecutedAt = &executedAt
	app.RefundID = refundID
	app.Message = message
	app.Status = PendingStatusExecuted
	records.Applications[index] = *app

	return s.saveLocked(records)
}

// ReopenAfterExecutionFailure 在退款执行失败后把申请恢复为等待确认。
//
// 这样用户可以再次确认并重试，同时保留原申请 ID、幂等键和固化参数。
func (s *RefundStore) ReopenAfterExecutionFailure(applicationID string, now time.Time) error {
	// 基础参数校验。
	if s == nil {
		return ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return ErrMissingApplicationID
	}

	// 状态恢复需要写锁，避免和确认、取消或执行结果写入并发。
	s.mu.Lock()
	defer s.mu.Unlock()

	records, err := s.loadLocked()
	if err != nil {
		return err
	}

	index, app, err := findApplicationIndex(records, applicationID)
	if err != nil {
		return err
	}

	// 只有“已确认但执行失败”的申请可以重新等待用户确认。
	if app.Status != PendingStatusConfirmed {
		return fmt.Errorf("只有已确认但执行失败的申请可以重试，当前状态：%s", app.Status)
	}

	// 如果恢复时已经过期，直接标记过期，不允许继续重试。
	if !app.ExpiresAt.IsZero() && now.After(app.ExpiresAt) {
		app.Status = PendingStatusExpired
		records.Applications[index] = *app
		if saveErr := s.saveLocked(records); saveErr != nil {
			return saveErr
		}
		return ErrPendingExpired
	}

	// 回到等待确认状态，并清空确认时间；申请 ID、幂等键和固化参数保持不变。
	app.Status = PendingStatusWaiting
	app.ConfirmedAt = nil
	records.Applications[index] = *app

	return s.saveLocked(records)
}

// loadLocked 从 JSON 文件读取全部申请。
//
// 调用方必须已经持有读锁或写锁。文件不存在时返回空结构，便于首次启动。
func (s *RefundStore) loadLocked() (refundStoreFile, error) {
	// 默认返回空数据，首次运行时文件还未创建。
	data := refundStoreFile{Version: 1, Applications: []RefundApplication{}}

	// 读取文件；文件不存在不是错误，其他读取错误需要返回。
	bytes, err := os.ReadFile(s.filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return data, nil
		}
		return data, fmt.Errorf("读取退款申请文件失败：%w", err)
	}

	// 空文件也按首次启动处理。
	if len(bytes) == 0 {
		return data, nil
	}

	// 解析 JSON；格式错误时不能静默忽略，否则会丢失已有申请。
	if err := json.Unmarshal(bytes, &data); err != nil {
		return refundStoreFile{}, fmt.Errorf("解析退款申请文件失败：%w", err)
	}

	// 兼容旧文件缺少 version 或 applications 字段的情况。
	if data.Version == 0 {
		data.Version = 1
	}
	if data.Applications == nil {
		data.Applications = []RefundApplication{}
	}

	return data, nil
}

// saveLocked 把全部申请写回 JSON 文件。
//
// 调用方必须已经持有写锁。写入时先写临时文件再替换，避免进程中断造成文件半写。
func (s *RefundStore) saveLocked(data refundStoreFile) error {
	// 确保数据目录存在。
	dir := filepath.Dir(s.filePath)
	if dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建退款数据目录失败：%w", err)
		}
	}

	// 按创建时间排序，方便人工查看文件时保持稳定顺序。
	sort.SliceStable(data.Applications, func(i, j int) bool {
		return data.Applications[i].CreatedAt.Before(data.Applications[j].CreatedAt)
	})

	// 格式化为缩进 JSON，方便直接打开检查。
	bytes, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化退款申请失败：%w", err)
	}

	// 先写入同目录临时文件，再通过 rename 原子替换正式文件。
	tempPath := s.filePath + ".tmp"
	if err := os.WriteFile(tempPath, bytes, 0o644); err != nil {
		return fmt.Errorf("写入退款申请临时文件失败：%w", err)
	}
	if err := os.Rename(tempPath, s.filePath); err != nil {
		return fmt.Errorf("替换退款申请文件失败：%w", err)
	}

	return nil
}

// findApplicationIndex 按申请 ID 查找记录下标和副本。
//
// 调用方必须已经持有锁。
func findApplicationIndex(data refundStoreFile, applicationID string) (int, *RefundApplication, error) {
	for i := range data.Applications {
		if data.Applications[i].ApplicationID == applicationID {
			app := data.Applications[i]
			return i, &app, nil
		}
	}
	return -1, nil, ErrRefundApplicationNotFound
}

// isActiveApplication 判断申请是否仍处于可确认或可执行状态。
func isActiveApplication(app *RefundApplication, now time.Time) bool {
	// 空申请不是活跃申请。
	if app == nil {
		return false
	}

	// 只有等待确认或已确认但尚未执行的申请，才会阻止重复创建。
	if app.Status != PendingStatusWaiting && app.Status != PendingStatusConfirmed {
		return false
	}

	// 没有过期时间视为长期有效；有过期时间时，当前时间不能晚于过期时间。
	return app.ExpiresAt.IsZero() || !now.After(app.ExpiresAt)
}
