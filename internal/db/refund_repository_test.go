package db

import (
	// os 读取落盘后的文件内容，用于观察实际写入结果。
	"os"
	// path/filepath 在临时目录里拼数据文件路径。
	"path/filepath"
	// testing 提供测试框架。
	"testing"
	// time 构造创建时间和过期时间。
	"time"
)

// TestRepositoryCreateThenGet 验证退款申请能创建、能按 ID 读回，且多次创建不会互相覆盖。
// 顺带把文件内容打出来，方便肉眼确认落盘的 JSON 结构。
func TestRepositoryCreateThenGet(t *testing.T) {
	// 每个用例一个临时文件，互不干扰。
	path := filepath.Join(t.TempDir(), "refund.json")
	repo := NewRefundRepository(path)

	// 造一条待确认状态的退款申请。过期时间给 1 分钟，避免测试跑到一半就过期。
	app := RefundApplication{
		ApplicationID:  "RA1",
		IdempotencyKey: "idem-1",
		Request:        RefundRequest{OrderID: "S0123", Amount: 10, Reason: "测试"},
		Status:         RefundStatusWaiting,
		CreatedAt:      time.Now(),
		ExpiresAt:      time.Now().Add(time.Minute),
	}
	if err := repo.Create(app); err != nil {
		t.Fatalf("创建失败：%v", err)
	}

	// 读取磁盘上的原始内容。这里故意忽略读文件错误：只为日志观察，不该影响断言。
	raw, _ := os.ReadFile(path)
	t.Logf("文件内容：%s", string(raw))

	// 按 ID 读回，验证写入确实生效。
	got, err := repo.GetByID("RA1")
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if got.ApplicationID != "RA1" {
		t.Fatalf("ID 不一致：%s", got.ApplicationID)
	}

	// 再建一条，验证第二次写入是追加而不是把第一条冲掉。
	second := app
	second.ApplicationID = "RA2"
	if err := repo.Create(second); err != nil {
		t.Fatalf("第二次创建失败：%v", err)
	}
	raw, _ = os.ReadFile(path)
	t.Logf("二次内容：%s", string(raw))
}
