package syncer

import (
	"context"
	"sync"
	"time"
)

// DynamicLimiter 是一个支持运行期热调速与 AIMD 熔断退避的令牌桶限速器。
type DynamicLimiter struct {
	mu          sync.Mutex
	targetRate  float64 // rows/sec；<= 0 表示不限速
	currentRate float64
	tokens      float64
	lastRefill  time.Time
}

func NewDynamicLimiter(rowsPerSec int64) *DynamicLimiter {
	r := float64(rowsPerSec)
	return &DynamicLimiter{
		targetRate:  r,
		currentRate: r,
		tokens:      r,
		lastRefill:  time.Now(),
	}
}

func (l *DynamicLimiter) SetRate(rowsPerSec int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := float64(rowsPerSec)
	l.targetRate = r
	l.currentRate = r
	if r > 0 && l.tokens > r {
		l.tokens = r
	}
}

func (l *DynamicLimiter) CurrentRate() int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return int64(l.currentRate)
}

// BackoffHalf 在源库负载越过软阈值时立即将速率减半
func (l *DynamicLimiter) BackoffHalf() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.currentRate <= 0 {
		return
	}
	l.currentRate = l.currentRate * 0.5
	if l.currentRate < 500 {
		l.currentRate = 500
	}
}

// RecoverStep 在源库负载回落后按 AIMD 线性爬坡 10% 直至目标速率
func (l *DynamicLimiter) RecoverStep() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.targetRate <= 0 || l.currentRate >= l.targetRate {
		return
	}
	l.currentRate += l.targetRate * 0.1
	if l.currentRate > l.targetRate {
		l.currentRate = l.targetRate
	}
}

func (l *DynamicLimiter) WaitN(ctx context.Context, n int) error {
	if n <= 0 {
		return nil
	}
	for {
		l.mu.Lock()
		rate := l.currentRate
		if rate <= 0 {
			l.mu.Unlock()
			return nil
		}
		now := time.Now()
		elapsed := now.Sub(l.lastRefill).Seconds()
		l.lastRefill = now
		l.tokens += elapsed * rate
		maxBurst := rate
		if float64(n) > maxBurst {
			maxBurst = float64(n)
		}
		if l.tokens > maxBurst {
			l.tokens = maxBurst
		}
		if l.tokens >= float64(n) {
			l.tokens -= float64(n)
			l.mu.Unlock()
			return nil
		}
		waitSec := (float64(n) - l.tokens) / rate
		l.mu.Unlock()

		delay := time.Duration(waitSec * float64(time.Second))
		if delay < 5*time.Millisecond {
			delay = 5 * time.Millisecond
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
