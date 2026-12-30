package service

import (
	// crypto/rand 生成密码学安全的随机数，用来做申请单号和退款单号。
	// 不用 math/rand 是因为它是可预测的，单号被人猜到就可能被恶意确认。
	"crypto/rand"
	// encoding/hex 把随机字节编码成十六进制字符串，便于人读和日志记录。
	"encoding/hex"
	// errors 提供哨兵错误和 errors.Is 判断，用于区分“状态不允许”和“系统故障”。
	"errors"
	// fmt 构造带上下文的业务错误信息。
	"fmt"
	// strings 清理入参空白、拼接幂等键。
	"strings"
	// time 处理创建时间、过期时间和注入的时钟。
	"time"

	// db 提供退款申请持久化和状态常量。
	"ai-agent/internal/db"
)

// 退款流程的哨兵错误。
// 定义成包级变量而不是每次新建，调用方（包括工具层）才能用 errors.Is 稳定判断原因，
// 再决定是提示用户、还是触发恢复逻辑。
var (
	// ErrRefundStoreNil 表示退款存储没装配好，属于启动期问题。
	ErrRefundStoreNil = errors.New("退款申请存储为空")
	// ErrPendingExists 表示同一订单已有等待处理的申请，防止重复发起。
	ErrPendingExists = errors.New("已存在待确认退款申请")
	// ErrAlreadyExecuted 表示申请已经执行完成，属于终态，不能再操作。
	ErrAlreadyExecuted = errors.New("退款申请已经执行完成")
	// ErrAlreadyCancelled 表示申请已被取消，也是终态。
	ErrAlreadyCancelled = errors.New("退款申请已经取消")
	// ErrPendingExpired 表示申请超过了有效期，必须重新发起。
	ErrPendingExpired = errors.New("退款申请已过期")
	// ErrMissingApplicationID 表示动作没带申请单号。
	ErrMissingApplicationID = errors.New("动作缺少 application_id")
)

// RefundRequest 是创建退款申请的输入。
// 用类型别名而不是重新定义结构，是为了让工具层和存储层共用同一个结构，避免来回转换。
type RefundRequest = db.RefundRequest

// RefundApplication 是退款申请持久化模型。
// 同样是别名：状态机字段（CreatedAt、ExpiresAt、ConfirmedAt 等）都在 db 包定义。
type RefundApplication = db.RefundApplication

// RefundResult 是退款受理结果。
// 它返回给模型，用来告诉用户“已经提交、多久到账”，不包含内部状态字段。
type RefundResult struct {
	// RefundID 是退款单号，用户后续查询进度用。
	RefundID string `json:"refund_id"`
	// OrderID 是原订单号。
	OrderID string `json:"order_id"`
	// Amount 是实际退款金额。
	Amount float64 `json:"amount"`
	// Status 是给人看的状态文案，例如“已受理”。
	Status string `json:"status"`
	// Message 是提示语，说明处理时效。
	Message string `json:"message"`
}

// RefundService 承载退款申请的创建、确认、取消、执行和失败恢复流程。
//
// 整个流程的状态机是：等待确认 → 已确认 → 已执行，或者 等待确认 → 已取消 / 已过期。
// 只有“已确认”才能执行，只有“等待确认”才能确认或取消，这些判断全在本文件里。
type RefundService struct {
	// repo 是持久化仓库，负责读写申请单。
	repo *db.RefundRepository
	// order 用来查订单状态和金额，退款前必须重新校验一次。
	order *OrderService
	// now 是时钟函数。做成字段而不是直接调 time.Now，是为了测试能注入固定时间，
	// 从而稳定地验证过期逻辑。
	now func() time.Time
}

// NewRefundService 创建退款服务。
// 两个依赖都做兜底，保证服务可用：退款服务缺失会让整个售后链路失效，没必要因此崩溃。
func NewRefundService(repo *db.RefundRepository, order *OrderService) *RefundService {
	if repo == nil {
		repo = db.NewDefaultRefundRepository()
	}
	if order == nil {
		order = NewOrderService()
	}
	// 时钟默认用真实时间，测试里可以用 SetNowForCompatibility 替换。
	return &RefundService{repo: repo, order: order, now: time.Now}
}

// CreateApplication 创建待确认退款申请。
//
// 这是“动钱”流程的起点，但它本身不动钱：只生成一张待确认的申请单，
// 真正的退款必须等用户明确确认后才由 ConfirmAndExecute 触发。
func (s *RefundService) CreateApplication(req RefundRequest) (RefundApplication, error) {
	// 存储缺失属于装配错误，直接返回哨兵错误。
	if s == nil || s.repo == nil {
		return RefundApplication{}, ErrRefundStoreNil
	}
	// 以下三条是基础参数校验，顺序从粗到细：先看有没有值，再看值是否合理。
	if strings.TrimSpace(req.OrderID) == "" {
		return RefundApplication{}, fmt.Errorf("order_id 不能为空")
	}
	// 金额必须为正，负数和 0 都属于参数错误。
	if req.Amount <= 0 {
		return RefundApplication{}, fmt.Errorf("退款金额必须大于 0")
	}
	// 原因必填，因为它会展示给用户确认，也是后续审批的依据。
	if strings.TrimSpace(req.Reason) == "" {
		return RefundApplication{}, fmt.Errorf("退款原因不能为空")
	}

	// 查订单。订单不存在或查询失败都在这里中断，不会创建一张挂空的申请单。
	order, err := s.order.GetByID(req.OrderID)
	if err != nil {
		return RefundApplication{}, err
	}
	// 订单当前是否可退，是业务规则而不是参数问题，所以单独判断并带上售后状态说明。
	if !order.Refundable {
		return RefundApplication{}, fmt.Errorf("订单 %s 当前不可退款：%s", req.OrderID, order.AfterSale)
	}
	// 金额上限校验：不能超过订单金额。复用纯函数，保证和确认阶段口径一致。
	if err := ValidateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundApplication{}, err
	}

	// 取当前时间，后面创建时间和过期时间都以它为基准。
	now := s.now()
	// 生成申请单号。失败说明随机源不可用，属于系统级故障。
	applicationID, err := newApplicationID()
	if err != nil {
		return RefundApplication{}, fmt.Errorf("生成退款申请 ID 失败：%w", err)
	}

	// 组装申请单。状态初始为“等待确认”，有效期由 db 包统一给。
	app := RefundApplication{
		ApplicationID: applicationID,
		// 幂等键由单号派生，保证同一张单重复提交也不会产生第二笔。
		IdempotencyKey: "idem-" + strings.ToLower(applicationID),
		Request:        req,
		Status:         db.RefundStatusWaiting,
		CreatedAt:      now,
		// 过期时间是创建时间加统一的有效期常量，避免各处自己算。
		ExpiresAt: now.Add(db.DefaultRefundTTL),
		Message:   "退款申请已创建，等待用户明确确认",
	}

	// 查这个订单已有的申请，防止同一订单堆出多张待确认单。
	existing, err := s.repo.FindByOrderID(req.OrderID)
	// “查不到”是正常情况（首次申请），只有真正的读失败才中断。
	if err != nil && !errors.Is(err, db.ErrRefundNotFound) {
		return RefundApplication{}, err
	}
	// 遍历已有申请：如果存在“仍然有效且处于活跃状态”的单，就拒绝重复创建。
	// 注意要同时判断状态和是否过期，过期的旧单不该挡住新申请。
	for _, item := range existing {
		if db.IsActiveStatus(item.Status) && !db.IsExpired(item, now) {
			return RefundApplication{}, fmt.Errorf("%w：订单 %s 已有退款申请 %s 等待处理", ErrPendingExists, req.OrderID, item.ApplicationID)
		}
	}

	// 落库。写失败会把错误原样返回，此时内存里没有半成品状态，不会污染后续判断。
	if err := s.repo.Create(app); err != nil {
		return RefundApplication{}, err
	}
	return app, nil
}

// ConfirmApplication 校验并把等待确认的申请迁移为已确认。
//
// 它只做状态迁移，不执行退款。执行是下一步的事，两步分开才能保证“确认”和“执行”各自可重试、可审计。
func (s *RefundService) ConfirmApplication(applicationID string) (*RefundApplication, error) {
	// 存储缺失或 id 为空都无法继续。
	if s == nil || s.repo == nil {
		return nil, ErrRefundStoreNil
	}
	if strings.TrimSpace(applicationID) == "" {
		return nil, ErrMissingApplicationID
	}

	// 先取单。不存在会返回存储层的“未找到”错误。
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return nil, err
	}
	// 固定一个时间点用于后面所有判断，避免两次取时间导致边界不一致。
	now := s.now()

	// 已执行：这是终态，但返回已执行的结果而不是错误丢弃，
	// 因为用户可能是重复点击，告诉他“已经退过了”比报错更友好。
	if app.Status == db.RefundStatusExecuted {
		return app, ErrAlreadyExecuted
	}
	// 已取消：同样是终态，不能再确认。
	if app.Status == db.RefundStatusCancelled {
		return nil, ErrAlreadyCancelled
	}
	// 只有“等待确认”才能被确认。其他任何中间状态都不允许跳过。
	if app.Status != db.RefundStatusWaiting {
		return nil, fmt.Errorf("当前退款申请状态不允许确认：%s", app.Status)
	}
	// 过期检查放在状态检查之后：过期的单要先把状态改成过期并落库，
	// 否则它会一直以“等待确认”的身份挡住这个订单的新申请。
	if db.IsExpired(*app, now) {
		app.Status = db.RefundStatusExpired
		if updateErr := s.repo.Update(*app); updateErr != nil {
			return nil, updateErr
		}
		return nil, ErrPendingExpired
	}

	// 走到这里说明可以确认：记录确认时间、把状态推到已确认、落库。
	confirmedAt := now
	app.ConfirmedAt = &confirmedAt
	app.Status = db.RefundStatusConfirmed
	if err := s.repo.Update(*app); err != nil {
		return nil, err
	}
	return app, nil
}

// ExecuteConfirmed 执行已经确认的退款申请。
//
// 这是真正“动钱”的一步（当前是模拟），所以在执行前把订单状态、可退性、金额重新校验一遍：
// 从创建申请到用户确认之间可能过了很久，订单状态可能已经变了。
func (s *RefundService) ExecuteConfirmed(app RefundApplication) (RefundResult, error) {
	// 状态必须是已确认，防止有人跳过确认直接执行。
	if app.Status != db.RefundStatusConfirmed {
		return RefundResult{}, fmt.Errorf("退款申请尚未确认，当前状态：%s", app.Status)
	}
	// 确认后也可能过期（有效期从创建时开始算），过期就不能执行。
	if db.IsExpired(app, s.now()) {
		return RefundResult{}, ErrPendingExpired
	}

	// 取出原始请求里的订单号和金额。
	req := app.Request
	// 重新查订单：这是“执行前二次校验”，避免用过期信息动钱。
	order, err := s.order.GetByID(req.OrderID)
	if err != nil {
		return RefundResult{}, err
	}
	// 可退性可能已经变化（比如已退款）。
	if !order.Refundable {
		return RefundResult{}, fmt.Errorf("订单 %s 当前已不可退款：%s", req.OrderID, order.AfterSale)
	}
	// 金额上限再校验一次，和创建阶段用同一个函数，保证口径一致。
	if err := ValidateRefundAmount(req.Amount, order.Amount); err != nil {
		return RefundResult{}, err
	}

	// 生成退款单号。它与申请单号是两个概念：申请是意向，退款是实际凭证。
	refundID, err := newRefundID()
	if err != nil {
		return RefundResult{}, fmt.Errorf("生成退款单号失败：%w", err)
	}
	// 当前是模拟执行：不调用真实支付网关，直接返回受理结果。
	// 接真实网关时，这里会是一次外部调用，失败要能被 IsRetryableExecutionError 识别。
	return RefundResult{
		RefundID: refundID,
		OrderID:  req.OrderID,
		Amount:   req.Amount,
		Status:   "已受理",
		Message:  "退款申请已提交，预计 1-3 个工作日处理",
	}, nil
}

// MarkExecuted 标记退款已执行。
//
// 把“执行成功”这个事实落库，是状态机的终态推进，之后这张单不能再被操作。
func (s *RefundService) MarkExecuted(applicationID, refundID, message string) error {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return err
	}
	// 已经是执行完成，重复标记没有意义，也不该覆盖原有的退款单号。
	if app.Status == db.RefundStatusExecuted {
		return ErrAlreadyExecuted
	}
	// 只有已确认的单才能被标记执行完成，防止跳过状态机。
	if app.Status != db.RefundStatusConfirmed {
		return fmt.Errorf("只有已确认的申请才能标记执行完成，当前状态：%s", app.Status)
	}

	// 记录执行时间、退款单号和最终提示语，然后把状态推到终态。
	executedAt := s.now()
	app.ExecutedAt = &executedAt
	app.RefundID = refundID
	app.Message = message
	app.Status = db.RefundStatusExecuted
	return s.repo.Update(*app)
}

// CancelApplication 取消等待确认的退款申请。
//
// 取消是安全的逆向操作，但仍然受状态机约束：已执行的不能取消。
func (s *RefundService) CancelApplication(applicationID string) (*RefundApplication, error) {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return nil, err
	}
	// 钱已经退出去，不能再取消。
	if app.Status == db.RefundStatusExecuted {
		return nil, ErrAlreadyExecuted
	}
	// 已经取消过：返回单据让调用方提示用户，而不是当错误处理。
	if app.Status == db.RefundStatusCancelled {
		return app, ErrAlreadyCancelled
	}

	// 记录取消时间并推进状态。
	cancelledAt := s.now()
	app.CancelledAt = &cancelledAt
	app.Status = db.RefundStatusCancelled
	if err := s.repo.Update(*app); err != nil {
		return nil, err
	}
	return app, nil
}

// ReopenAfterFailure 在可重试的执行失败后恢复为等待确认。
//
// 作用是把单据从“已确认”退回“等待确认”，这样用户可以重新点确认再试一次，
// 而不必重新发起一张新申请——重新发起会产生新的单号和幂等键，反而增加混乱。
func (s *RefundService) ReopenAfterFailure(applicationID string) error {
	app, err := s.repo.GetByID(applicationID)
	if err != nil {
		return err
	}
	// 只有“已确认”才谈得上“执行失败后恢复”；其他状态说明调用时机不对。
	if app.Status != db.RefundStatusConfirmed {
		return fmt.Errorf("只有已确认但执行失败的申请可以重试，当前状态：%s", app.Status)
	}
	// 过期了就彻底作废，不再允许退回等待确认。
	if db.IsExpired(*app, s.now()) {
		app.Status = db.RefundStatusExpired
		if updateErr := s.repo.Update(*app); updateErr != nil {
			return updateErr
		}
		return ErrPendingExpired
	}

	// 退回等待确认，并清掉确认时间，避免历史时间误导后续判断。
	app.Status = db.RefundStatusWaiting
	app.ConfirmedAt = nil
	return s.repo.Update(*app)
}

// GetApplication 查询申请。
// 只是对存储层的一层转发，存在的意义是让调用方不必直接依赖 db 包。
func (s *RefundService) GetApplication(applicationID string) (*RefundApplication, error) {
	return s.repo.GetByID(applicationID)
}

// ConfirmAndExecute 完成确认、执行退款和状态落库。
//
// 这是工具层 confirmRefund 对应的完整动作，三步串起来：确认 → 执行 → 标记完成。
// 执行失败且错误可重试时，会把申请恢复为等待确认，避免用户重复发起。
func (s *RefundService) ConfirmAndExecute(applicationID string) (RefundResult, error) {
	// 第一步：确认。状态非法、已过期都在这里挡掉。
	app, err := s.ConfirmApplication(applicationID)
	if err != nil {
		return RefundResult{}, err
	}

	// 第二步：执行。这里是唯一可能产生外部副作用的环节。
	result, err := s.ExecuteConfirmed(*app)
	if err != nil {
		// 可重试错误（比如下游超时）就把单子退回等待确认，让用户能再试。
		if IsRetryableExecutionError(err) {
			if reopenErr := s.ReopenAfterFailure(app.ApplicationID); reopenErr != nil {
				// 恢复也失败时两条信息都要带上，否则排查时只能看到其中一半。
				return RefundResult{}, fmt.Errorf("退款执行失败，且恢复申请状态失败：%w；原始错误：%v", reopenErr, err)
			}
		}
		// 不可重试的错误（已过期、已取消、已执行）直接返回，不恢复状态。
		return RefundResult{}, err
	}

	// 第三步：落库标记执行完成。这一步失败意味着钱可能已经出去但状态没记上，
	// 属于必须人工介入的严重情况，所以按失败返回。
	if err := s.MarkExecuted(app.ApplicationID, result.RefundID, result.Message); err != nil {
		return RefundResult{}, err
	}
	return result, nil
}

// SetNowForCompatibility 仅用于旧测试和旧入口注入固定时间。
//
// 有了它，测试可以在不 sleep 的前提下验证过期逻辑。
// 名字里带 Compatibility 是提醒：新代码不要依赖它，正式做法是构造时注入时钟。
func (s *RefundService) SetNowForCompatibility(now time.Time) {
	if s != nil {
		// 把时钟换成一个永远返回固定时间的函数。
		s.now = func() time.Time { return now }
	}
}

// IsRetryableExecutionError 判断执行失败是否可以恢复后重试。
//
// 判断依据是“失败原因是否属于状态问题”：
// 已过期、已取消、已执行都属于终态，重试只会再失败一次，所以不可重试；
// 其余（网络、超时、下游临时故障）都当作可重试。
func IsRetryableExecutionError(err error) bool {
	if errors.Is(err, ErrPendingExpired) || errors.Is(err, ErrAlreadyCancelled) || errors.Is(err, ErrAlreadyExecuted) {
		return false
	}
	return true
}

// newApplicationID 生成退款申请单号，格式是 RA 加 16 位十六进制。
// 用 8 字节随机数，碰撞概率极低，也不需要依赖数据库自增。
func newApplicationID() (string, error) {
	b := make([]byte, 8)
	// 随机源失败说明系统熵不足，属于严重故障，直接返回错误。
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RA" + strings.ToUpper(hex.EncodeToString(b)), nil
}

// newRefundID 生成退款单号，格式是 RF 加 16 位十六进制。
// 和申请单号用不同前缀，便于日志和客服快速区分两者。
func newRefundID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "RF" + strings.ToUpper(hex.EncodeToString(b)), nil
}
