package tool

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// newTestRefundStore 创建一个指向临时目录 JSON 文件的仓储，避免测试污染项目数据。
func newTestRefundStore(t *testing.T) *RefundStore {
	t.Helper()
	path := filepath.Join(t.TempDir(), "refund_applications.json")
	return NewRefundStore(path)
}

func TestRefundStoreCreateConfirmAndMarkExecuted(t *testing.T) {
	store := newTestRefundStore(t)
	now := time.Now()
	app := RefundApplication{
		ApplicationID:  "RA1",
		IdempotencyKey: "idem-1",
		Request: RefundRequest{
			OrderID: "S0123",
			Amount:  399,
			Reason:  "商品质量问题",
		},
	}

	// 第一次创建应成功。
	if err := store.CreateApplication(app, now); err != nil {
		t.Fatalf("创建退款申请失败：%v", err)
	}

	// 同一订单存在活跃申请时，重复创建应被拦截。
	if err := store.CreateApplication(app, now); !errors.Is(err, ErrPendingExists) {
		t.Fatalf("重复创建应返回 ErrPendingExists，实际：%v", err)
	}

	// 按申请 ID 确认。
	confirmed, err := store.ConfirmApplication("RA1", now)
	if err != nil {
		t.Fatalf("确认申请失败：%v", err)
	}
	if confirmed.Status != PendingStatusConfirmed {
		t.Fatalf("确认后状态应为 %s，实际：%s", PendingStatusConfirmed, confirmed.Status)
	}

	// 执行 Mock 退款。
	result, err := ConfirmAndExecuteRefund(*confirmed)
	if err != nil {
		t.Fatalf("执行退款失败：%v", err)
	}
	if result.OrderID != "S0123" || result.Amount != 399 {
		t.Fatalf("退款结果参数不一致：%+v", result)
	}

	// 执行成功后记录结果。
	if err := store.MarkExecuted(confirmed.ApplicationID, result.RefundID, result.Message, now); err != nil {
		t.Fatalf("标记执行完成失败：%v", err)
	}

	// 已执行的申请不能再次确认。
	_, err = store.ConfirmApplication("RA1", now)
	if !errors.Is(err, ErrAlreadyExecuted) {
		t.Fatalf("重复确认应返回 ErrAlreadyExecuted，实际：%v", err)
	}
}

func TestRefundStoreCancelApplication(t *testing.T) {
	store := newTestRefundStore(t)
	now := time.Now()
	app := RefundApplication{
		ApplicationID:  "RA2",
		IdempotencyKey: "idem-2",
		Request: RefundRequest{
			OrderID: "S0123",
			Amount:  10,
			Reason:  "用户取消",
		},
	}

	if err := store.CreateApplication(app, now); err != nil {
		t.Fatalf("创建申请失败：%v", err)
	}

	// 按申请 ID 取消。
	cancelled, err := store.CancelApplication("RA2", now)
	if err != nil {
		t.Fatalf("取消申请失败：%v", err)
	}
	if cancelled.Status != PendingStatusCancelled {
		t.Fatalf("取消后状态应为 %s，实际：%s", PendingStatusCancelled, cancelled.Status)
	}

	// 已取消的申请不能再次确认。
	_, err = store.ConfirmApplication("RA2", now)
	if !errors.Is(err, ErrAlreadyCancelled) {
		t.Fatalf("取消后确认应返回 ErrAlreadyCancelled，实际：%v", err)
	}
}

func TestRefundStoreExpiredApplicationCannotConfirm(t *testing.T) {
	store := newTestRefundStore(t)
	now := time.Now()
	app := RefundApplication{
		ApplicationID:  "RA3",
		IdempotencyKey: "idem-3",
		Request: RefundRequest{
			OrderID: "S0123",
			Amount:  10,
			Reason:  "过期测试",
		},
		ExpiresAt: now.Add(-time.Minute),
	}

	if err := store.CreateApplication(app, now); err != nil {
		t.Fatalf("创建申请失败：%v", err)
	}

	// 过期申请确认时应返回 ErrPendingExpired。
	_, err := store.ConfirmApplication("RA3", now)
	if !errors.Is(err, ErrPendingExpired) {
		t.Fatalf("过期确认应返回 ErrPendingExpired，实际：%v", err)
	}
}

func TestCreateRefundApplicationRejectsInvalidOrder(t *testing.T) {
	_, err := CreateRefundApplication(RefundRequest{
		OrderID: "UNKNOWN",
		Amount:  10,
		Reason:  "测试",
	})
	if err == nil {
		t.Fatal("未知订单不应创建退款申请")
	}
}

func TestCreateRefundApplicationRejectsAmountOverOrder(t *testing.T) {
	_, err := CreateRefundApplication(RefundRequest{
		OrderID: "S0123",
		Amount:  400,
		Reason:  "超过订单金额",
	})
	if err == nil {
		t.Fatal("超过订单金额不应创建退款申请")
	}
}
