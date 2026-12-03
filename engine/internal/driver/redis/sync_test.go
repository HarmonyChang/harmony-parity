package redis

import (
	"testing"
	"time"
)

func TestNormalizeRestoreTTL(t *testing.T) {
	// 1. 已过期 / 不存在 (-2) 必须跳过
	if _, skip := normalizeRestoreTTL(-2, true, 0); !skip {
		t.Fatal("expected skip=true for missing/expired key (-2)")
	}

	// 2. 永不过期 (-1) 应返回 0 且不跳过
	if ttl, skip := normalizeRestoreTTL(-1, true, 5000); skip || ttl != 0 {
		t.Fatalf("expected ttl=0 skip=false for persistent key, got ttl=%v skip=%v", ttl, skip)
	}

	// 3. 临近过期 (< 5000ms) 且设置了阈值时跳过
	if _, skip := normalizeRestoreTTL(3*time.Second, true, 5000); !skip {
		t.Fatal("expected skip=true for key expiring under threshold")
	}

	// 4. 正常剩余时间应精确保留
	if ttl, skip := normalizeRestoreTTL(12500*time.Millisecond, true, 5000); skip || ttl != 12500*time.Millisecond {
		t.Fatalf("expected exact 12500ms TTL preserved, got ttl=%v skip=%v", ttl, skip)
	}

	// 5. 不保留 TTL 模式应归零且不跳过
	if ttl, skip := normalizeRestoreTTL(3*time.Second, false, 5000); skip || ttl != 0 {
		t.Fatalf("expected ttl=0 skip=false when preserveTTL=false, got ttl=%v skip=%v", ttl, skip)
	}
}
