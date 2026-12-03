package masker

import (
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestMaskerStrategies(t *testing.T) {
	pipe, err := NewPipeline([]model.MaskRule{
		{Table: "*", Column: "email", Strategy: StrategyEmail},
		{Table: "users", Column: "mobile", Strategy: StrategyPhone},
		{Table: "users", Column: "id_card", Strategy: StrategyIDCard},
		{Table: "users", Column: "real_name", Strategy: StrategyName},
		{Table: "users", Column: "ext_uid", Strategy: StrategyHash, Salt: "s1"},
		{Table: "users", Column: "secret_note", Strategy: StrategyNull},
		{Table: "users", Column: "token", Strategy: StrategyFixed, Value: "REDACTED"},
		// 精确表名覆盖通配符规则
		{Table: "users", Column: "email", Strategy: StrategyFixed, Value: "masked@test.local"},
	})
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}

	cols := []string{"id", "mobile", "email", "id_card", "real_name", "ext_uid", "secret_note", "token"}
	tm := pipe.ForTable("USERS", cols)
	if tm == nil {
		t.Fatal("expected TableMasker for USERS")
	}

	raw := []any{
		int64(101),
		"13812345678",
		"alice@example.com",
		"11010519900101123X",
		"张三丰",
		"u-998877",
		"private",
		"tok-abc",
	}
	got := tm.MaskRow(raw)

	if got[0] != int64(101) {
		t.Fatalf("id should stay untouched, got %v", got[0])
	}
	if got[1] != "138****5678" {
		t.Fatalf("mobile mismatch: got %v", got[1])
	}
	if got[2] != "masked@test.local" {
		t.Fatalf("exact table rule should override wildcard email rule, got %v", got[2])
	}
	if got[3] != "110105********123X" {
		t.Fatalf("id_card mismatch: got %v", got[3])
	}
	if got[4] != "张**" {
		t.Fatalf("real_name mismatch: got %v", got[4])
	}
	if got[5] == "u-998877" || len(got[5].(string)) != 32 {
		t.Fatalf("hash mismatch: got %v", got[5])
	}
	// 一致性哈希确定性验证
	gotAgain := tm.MaskRow(raw)
	if got[5] != gotAgain[5] {
		t.Fatalf("consistent hash must be deterministic: %v vs %v", got[5], gotAgain[5])
	}
	if got[6] != nil {
		t.Fatalf("null strategy should produce nil, got %v", got[6])
	}
	if got[7] != "REDACTED" {
		t.Fatalf("fixed strategy mismatch: got %v", got[7])
	}

	// 验证另一张表命中通配符 email 脱敏
	tmOrders := pipe.ForTable("orders", []string{"id", "email"})
	if tmOrders == nil {
		t.Fatal("expected wildcard TableMasker for orders")
	}
	gotOrder := tmOrders.MaskRow([]any{int64(1), "harmony@example.com"})
	if gotOrder[1] != "h***@example.com" {
		t.Fatalf("wildcard email mismatch: got %v", gotOrder[1])
	}

	// NULL 值在 phone/email 等策略下保持 nil，不误改语义
	gotNull := tmOrders.MaskRow([]any{int64(2), nil})
	if gotNull[1] != nil {
		t.Fatalf("nil value should remain nil under email strategy, got %v", gotNull[1])
	}
}

func TestValidateInvalidRule(t *testing.T) {
	if _, err := NewPipeline([]model.MaskRule{{Table: "users", Column: "mobile", Strategy: "invalid"}}); err == nil {
		t.Fatal("expected error for invalid strategy")
	}
	if _, err := NewPipeline([]model.MaskRule{{Table: "", Column: "mobile", Strategy: StrategyPhone}}); err == nil {
		t.Fatal("expected error for empty table")
	}
}
