package db

import (
	// errors 用于统一的哨兵错误。
	"errors"
	// fmt 构造带字段名的校验错误。
	"fmt"
	// strings 判断字段是否为空。
	"strings"
	// time 参与过期判断和时间兜底。
	"time"
)

// refundFile 是退款数据文件的顶层结构。
//
// 带一个 Version 字段是留给未来格式迁移用的：
// 以后字段变了可以先读版本号再决定怎么解析，不至于直接把旧文件当损坏。
type refundFile struct {
	// Version 是文件格式版本，当前固定为 1。
	Version int `json:"version"`
	// Applications 是全部退款申请，按创建时间升序排列。
	Applications []RefundApplication `json:"applications"`
}

// RefundRepository 负责退款申请的基础数据访问。
//
// 它只提供创建、查询、更新等持久化能力；
// 是否允许确认、取消、过期、重复创建等规则由 service 层判断。
// 这一层刻意保持“哑”，是因为业务规则会变，而存取方式相对稳定。
type RefundRepository struct {
	// store 是底层 JSON 文件存储，负责原子写入和并发保护。
	store *JSONStore
}

// NewRefundRepository 用指定文件路径创建 Repository。
func NewRefundRepository(filePath string) *RefundRepository {
	return &RefundRepository{store: NewJSONStore(filePath)}
}

// NewDefaultRefundRepository 使用默认 JSON 文件创建 Repository。
// 这是生产路径，测试可以直接用 NewRefundRepository 指定临时文件。
func NewDefaultRefundRepository() *RefundRepository {
	return NewRefundRepository(DefaultRefundStorePath)
}

// Create 校验基础字段并追加一条退款申请。
//
// 这里只做数据完整性校验，不判断订单是否可退款、是否重复申请等业务规则。
// 用 Mutate 而不是“读出来再写回去”，是为了让整个追加过程在同一个锁里完成，
// 避免两个并发请求各自读到旧列表、分别写回，把对方的记录冲掉。
func (r *RefundRepository) Create(app RefundApplication) error {
	// 存储不可用或字段不完整都不该落库。
	if r == nil || r.store == nil {
		return ErrStoreNil
	}
	if err := validateRefundApplication(app); err != nil {
		return err
	}

	// Mutate 传入的是默认空结构，文件不存在时会以它为起点。
	return r.store.Mutate(&refundFile{Version: 1, Applications: []RefundApplication{}}, func(raw any) (any, error) {
		// raw 是存储层读出来的原始数据，可能是值也可能是指针，统一归一化。
		records := normalizeRefundFile(raw)
		// 追加到列表末尾。
		records.Applications = append(records.Applications, app)
		// 保持按创建时间排序，读取时就不需要再排。
		SortRefundApplications(records.Applications)
		return records, nil
	})
}

// GetByID 按申请 ID 查询退款申请。
//
// 返回指针而不是值，是为了让调用方在拿到后能原地修改字段，
// 但注意修改后必须显式 Update 才会落库。
func (r *RefundRepository) GetByID(applicationID string) (*RefundApplication, error) {
	if r == nil || r.store == nil {
		return nil, ErrStoreNil
	}
	// 空 ID 直接拒绝，避免返回一条随机的记录。
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrRefundIDRequired
	}

	// 读整个文件再线性查找。数据量小，比维护索引简单得多。
	var records refundFile
	if err := r.store.Read(refundFile{Version: 1, Applications: []RefundApplication{}}, &records); err != nil {
		return nil, err
	}

	// 找到后复制一份再取地址：直接对循环变量取地址会拿到同一个变量，
	// 这是 Go 里常见的坑，复制一份最稳妥。
	for i := range records.Applications {
		if records.Applications[i].ApplicationID == applicationID {
			app := records.Applications[i]
			return &app, nil
		}
	}
	// 查不到是正常业务情况，返回哨兵错误让上层能用 errors.Is 判断。
	return nil, ErrRefundNotFound
}

// Update 按申请 ID 整体更新一条退款申请。
//
// “整体更新”意味着调用方要拿着完整结构来，缺字段会被覆盖成零值。
// 这样做是因为状态机每一步都会同时改多个字段（状态 + 时间戳），
// 整体替换比逐字段打补丁更不容易漏。
func (r *RefundRepository) Update(app RefundApplication) error {
	if r == nil || r.store == nil {
		return ErrStoreNil
	}
	if strings.TrimSpace(app.ApplicationID) == "" {
		return ErrRefundIDRequired
	}

	// 同样用 Mutate 保证“找到 → 替换 → 写回”在一个锁里完成。
	return r.store.Mutate(&refundFile{Version: 1, Applications: []RefundApplication{}}, func(raw any) (any, error) {
		records := normalizeRefundFile(raw)
		// 先定位下标，找不到就返回未找到，此时不会写文件。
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
		// 原地替换并重新排序（创建时间没变，排序结果通常不变，但保持一致）。
		records.Applications[index] = app
		SortRefundApplications(records.Applications)
		return records, nil
	})
}

// FindByOrderID 返回指定订单的全部退款申请。
//
// 返回全部而不是最新一条，因为业务层要判断“有没有仍在有效期的活跃申请”，
// 历史记录也要保留给审计。
func (r *RefundRepository) FindByOrderID(orderID string) ([]RefundApplication, error) {
	if r == nil || r.store == nil {
		return nil, ErrStoreNil
	}
	// 这里复用 ErrRefundIDRequired 做空值保护，虽然语义上是订单号而非申请单号。
	if strings.TrimSpace(orderID) == "" {
		return nil, ErrRefundIDRequired
	}

	var records refundFile
	if err := r.store.Read(refundFile{Version: 1, Applications: []RefundApplication{}}, &records); err != nil {
		return nil, err
	}

	// 初始化成空切片而不是 nil，保证序列化结果是 [] 而不是 null。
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
// 否则类型断言失败会把已有申请全部丢掉——这是最危险的一类 bug，
// 因为现象是“数据莫名消失”，而不是报错。
func normalizeRefundFile(raw any) refundFile {
	var records refundFile
	switch value := raw.(type) {
	case refundFile:
		records = value
	case *refundFile:
		// 指针为空说明上层传了 nil，此时只能从空结构开始。
		if value == nil {
			return refundFile{Version: 1, Applications: []RefundApplication{}}
		}
		records = *value
	default:
		// 类型不认识（比如上层传了别的结构），同样从空开始，避免 panic。
		return refundFile{Version: 1, Applications: []RefundApplication{}}
	}

	// 补默认版本号，兼容手写的、没有 version 字段的文件。
	if records.Version == 0 {
		records.Version = 1
	}
	// 把 nil 切片换成空切片，保证 JSON 输出是 [] 而不是 null。
	if records.Applications == nil {
		records.Applications = []RefundApplication{}
	}
	return records
}

// validateRefundApplication 校验落库前的必需字段。
//
// 用 %w 包住 ErrRefundDataInvalid，让调用方既能拿到具体字段提示，
// 又能用 errors.Is 判断这属于“数据不完整”这一类错误。
func validateRefundApplication(app RefundApplication) error {
	if strings.TrimSpace(app.ApplicationID) == "" {
		return fmt.Errorf("%w：application_id 不能为空", ErrRefundDataInvalid)
	}
	// 幂等键必填，缺了就没法防止重复创建。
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
//
// 作用是“值为零就用兜底值”，避免把零值时间写进文件后无法参与过期比较。
func EnsureTime(value, fallback time.Time) time.Time {
	if value.IsZero() {
		return fallback
	}
	return value
}

// IsActiveStatus 判断状态是否仍处于等待确认或已确认。
//
// 这是数据状态判断，供业务层做重复申请检查；Repository 本身不据此拦截。
// 把判断放在这里是为了让“哪些状态算活跃”只有一个定义处。
func IsActiveStatus(status string) bool {
	return status == RefundStatusWaiting || status == RefundStatusConfirmed
}

// IsExpired 判断申请是否已过期。
//
// 零值过期时间被当成“没有有效期”，不判过期——
// 这样手写或旧格式数据不会因为缺少字段而被误判成全部过期。
func IsExpired(app RefundApplication, now time.Time) bool {
	return !app.ExpiresAt.IsZero() && now.After(app.ExpiresAt)
}

// ErrInvalidStatus 是工具层状态机错误，保留在 db 包仅用于统一错误判断。
// 放在这里而不是 service 包，是为了让错误判断不依赖业务包。
var ErrInvalidStatus = errors.New("当前退款申请状态不允许执行该操作")
