package db

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRepositoryCreateThenGet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "refund.json")
	repo := NewRefundRepository(path)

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

	raw, _ := os.ReadFile(path)
	t.Logf("文件内容：%s", string(raw))

	got, err := repo.GetByID("RA1")
	if err != nil {
		t.Fatalf("读取失败：%v", err)
	}
	if got.ApplicationID != "RA1" {
		t.Fatalf("ID 不一致：%s", got.ApplicationID)
	}

	second := app
	second.ApplicationID = "RA2"
	if err := repo.Create(second); err != nil {
		t.Fatalf("第二次创建失败：%v", err)
	}
	raw, _ = os.ReadFile(path)
	t.Logf("二次内容：%s", string(raw))
}
