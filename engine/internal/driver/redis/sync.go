package redis

import (
	"context"
	"fmt"
	"strconv"
	"time"

	goredis "github.com/redis/go-redis/v9"
)

type SyncOptions struct {
	Pattern              string `json:"pattern"`
	ScanCount            int64  `json:"scan_count"`
	BigKeyThresholdBytes int64  `json:"big_key_threshold_bytes"`
	PreserveTTL          bool   `json:"preserve_ttl"`
	SkipExpiringUnderMS  int64  `json:"skip_expiring_under_ms"`
	ReplaceExisting      bool   `json:"replace_existing"`
	MaxPreviewKeys       int    `json:"max_preview_keys"`
}

type KeyDiffSample struct {
	Key         string `json:"key"`
	SrcType     string `json:"src_type"`
	DstType     string `json:"dst_type,omitempty"`
	PTTLMS      int64  `json:"pttl_ms"`
	MemoryBytes int64  `json:"memory_bytes"`
	Status      string `json:"status"` // MISSING_IN_DST | EXISTS_IN_DST | TYPE_CONFLICT
	IsBigKey    bool   `json:"is_big_key"`
}

type PreviewResult struct {
	ScannedKeys   int             `json:"scanned_keys"`
	MissingInDst  int             `json:"missing_in_dst"`
	ExistsInDst   int             `json:"exists_in_dst"`
	TypeConflicts int             `json:"type_conflicts"`
	BigKeyCount   int             `json:"big_key_count"`
	Truncated     bool            `json:"truncated"`
	TypeCounts    map[string]int  `json:"type_counts"`
	Samples       []KeyDiffSample `json:"samples"`
}

type SyncResult struct {
	ScannedKeys     int64 `json:"scanned_keys"`
	SyncedKeys      int64 `json:"synced_keys"`
	BigKeysSplit    int64 `json:"big_keys_split"`
	SkippedExisting int64 `json:"skipped_existing"`
	SkippedExpired  int64 `json:"skipped_expired"`
	FailedKeys      int64 `json:"failed_keys"`
	ElapsedMS       int64 `json:"elapsed_ms"`
}

func normalizeSyncOptions(opts *SyncOptions) {
	if opts.Pattern == "" {
		opts.Pattern = "*"
	}
	if opts.ScanCount <= 0 {
		opts.ScanCount = 500
	}
	if opts.ScanCount > 5000 {
		opts.ScanCount = 5000
	}
	if opts.BigKeyThresholdBytes <= 0 {
		opts.BigKeyThresholdBytes = 10 * 1024 * 1024 // 默认 10 MB
	}
	if opts.MaxPreviewKeys <= 0 {
		opts.MaxPreviewKeys = 5000
	}
}

// normalizeRestoreTTL 将 Redis PTTL 毫秒返回值转换为 RESTORE / PEXPIRE 语义。
// skip=true 表示键已过期或低于临近过期阈值应跳过。
func normalizeRestoreTTL(pttl time.Duration, preserveTTL bool, skipUnderMS int64) (restoreTTL time.Duration, skip bool) {
	// go-redis PTTL 返回：-2ns 键不存在 / 已过期，-1ns 永不过期
	if pttl == -2 {
		return 0, true
	}
	if !preserveTTL || pttl <= 0 {
		return 0, false
	}
	if skipUnderMS > 0 && pttl.Milliseconds() < skipUnderMS {
		return 0, true
	}
	return pttl, false
}

// PreviewDiff 使用非阻塞 SCAN + Pipeline 抽样对比源库与目标库键空间，绝不使用 KEYS *
func (s *Session) PreviewDiff(ctx context.Context, dst *Session, opts SyncOptions) (*PreviewResult, error) {
	normalizeSyncOptions(&opts)

	res := &PreviewResult{
		TypeCounts: make(map[string]int),
		Samples:    make([]KeyDiffSample, 0, 200),
	}

	seen := make(map[string]struct{}, 1024)
	var cursor uint64

	for {
		keys, nextCursor, err := s.client.Scan(ctx, cursor, opts.Pattern, opts.ScanCount).Result()
		if err != nil {
			return nil, fmt.Errorf("Redis 源库 SCAN 扫描失败: %w", err)
		}

		batch := make([]string, 0, len(keys))
		for _, k := range keys {
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			batch = append(batch, k)
			if len(seen) >= opts.MaxPreviewKeys {
				res.Truncated = true
				break
			}
		}

		if len(batch) > 0 {
			if err := s.inspectPreviewBatch(ctx, dst, batch, opts, res); err != nil {
				return nil, err
			}
		}

		if nextCursor == 0 || res.Truncated {
			break
		}
		cursor = nextCursor
	}

	return res, nil
}

func (s *Session) inspectPreviewBatch(ctx context.Context, dst *Session, keys []string, opts SyncOptions, res *PreviewResult) error {
	srcPipe := s.client.Pipeline()
	typeCmds := make([]*goredis.StatusCmd, len(keys))
	ttlCmds := make([]*goredis.DurationCmd, len(keys))
	memCmds := make([]*goredis.IntCmd, len(keys))
	for i, k := range keys {
		typeCmds[i] = srcPipe.Type(ctx, k)
		ttlCmds[i] = srcPipe.PTTL(ctx, k)
		memCmds[i] = srcPipe.MemoryUsage(ctx, k)
	}
	_, _ = srcPipe.Exec(ctx)

	dstPipe := dst.client.Pipeline()
	dstTypeCmds := make([]*goredis.StatusCmd, len(keys))
	for i, k := range keys {
		dstTypeCmds[i] = dstPipe.Type(ctx, k)
	}
	_, _ = dstPipe.Exec(ctx)

	for i, k := range keys {
		srcType, err := typeCmds[i].Result()
		if err != nil || srcType == "none" {
			continue
		}
		res.ScannedKeys++
		res.TypeCounts[srcType]++

		pttl, _ := ttlCmds[i].Result()
		memBytes, _ := memCmds[i].Result() // 老版本不支持 MEMORY USAGE 时回退为 0
		isBig := memBytes >= opts.BigKeyThresholdBytes
		if isBig {
			res.BigKeyCount++
		}

		dstType, _ := dstTypeCmds[i].Result()
		status := "MISSING_IN_DST"
		if dstType == "" || dstType == "none" {
			res.MissingInDst++
		} else if dstType != srcType {
			status = "TYPE_CONFLICT"
			res.TypeConflicts++
		} else {
			status = "EXISTS_IN_DST"
			res.ExistsInDst++
		}

		if len(res.Samples) < 200 || isBig || status == "TYPE_CONFLICT" {
			if len(res.Samples) < 300 {
				pttlMS := int64(-1)
				if pttl > 0 {
					pttlMS = pttl.Milliseconds()
				}
				res.Samples = append(res.Samples, KeyDiffSample{
					Key:         k,
					SrcType:     srcType,
					DstType:     dstType,
					PTTLMS:      pttlMS,
					MemoryBytes: memBytes,
					Status:      status,
					IsBigKey:    isBig,
				})
			}
		}
	}
	return nil
}

// ExecuteSync 基于 SCAN + Pipeline DUMP/RESTORE 执行同构 Redis 迁移，超阈值大键自动降级分批集合写入防止主线程阻塞
func (s *Session) ExecuteSync(ctx context.Context, dst *Session, opts SyncOptions) (*SyncResult, error) {
	return s.ExecuteSyncWithProgress(ctx, dst, opts, nil)
}

// ExecuteSyncWithProgress 在每完成一个 SCAN 批次后回调最新进度快照，供流式 SSE 监控实时展示
func (s *Session) ExecuteSyncWithProgress(ctx context.Context, dst *Session, opts SyncOptions, onProgress func(SyncResult)) (*SyncResult, error) {
	normalizeSyncOptions(&opts)
	start := time.Now()
	res := &SyncResult{}
	seen := make(map[string]struct{}, 4096)
	var cursor uint64

	for {
		if ctx.Err() != nil {
			res.ElapsedMS = time.Since(start).Milliseconds()
			return res, ctx.Err()
		}
		keys, nextCursor, err := s.client.Scan(ctx, cursor, opts.Pattern, opts.ScanCount).Result()
		if err != nil {
			res.ElapsedMS = time.Since(start).Milliseconds()
			return res, fmt.Errorf("Redis SCAN 失败: %w", err)
		}

		batch := make([]string, 0, len(keys))
		for _, k := range keys {
			if _, dup := seen[k]; dup {
				continue
			}
			seen[k] = struct{}{}
			batch = append(batch, k)
		}

		if len(batch) > 0 {
			if err := s.syncBatch(ctx, dst, batch, opts, res); err != nil {
				res.ElapsedMS = time.Since(start).Milliseconds()
				return res, err
			}
		}

		res.ElapsedMS = time.Since(start).Milliseconds()
		if onProgress != nil {
			onProgress(*res)
		}

		if nextCursor == 0 {
			break
		}
		cursor = nextCursor
	}

	res.ElapsedMS = time.Since(start).Milliseconds()
	return res, nil
}

func (s *Session) syncBatch(ctx context.Context, dst *Session, keys []string, opts SyncOptions, res *SyncResult) error {
	// 1. 批量探查源键类型、PTTL 与内存体积
	metaPipe := s.client.Pipeline()
	typeCmds := make([]*goredis.StatusCmd, len(keys))
	ttlCmds := make([]*goredis.DurationCmd, len(keys))
	memCmds := make([]*goredis.IntCmd, len(keys))
	for i, k := range keys {
		typeCmds[i] = metaPipe.Type(ctx, k)
		ttlCmds[i] = metaPipe.PTTL(ctx, k)
		memCmds[i] = metaPipe.MemoryUsage(ctx, k)
	}
	_, _ = metaPipe.Exec(ctx)

	var existsCmds []*goredis.IntCmd
	if !opts.ReplaceExisting {
		dstPipe := dst.client.Pipeline()
		existsCmds = make([]*goredis.IntCmd, len(keys))
		for i, k := range keys {
			existsCmds[i] = dstPipe.Exists(ctx, k)
		}
		_, _ = dstPipe.Exec(ctx)
	}

	type normalItem struct {
		key string
		ttl time.Duration
	}
	normalKeys := make([]normalItem, 0, len(keys))

	for i, k := range keys {
		srcType, err := typeCmds[i].Result()
		if err != nil || srcType == "none" {
			continue
		}
		res.ScannedKeys++

		if !opts.ReplaceExisting && existsCmds != nil {
			if exists, _ := existsCmds[i].Result(); exists > 0 {
				res.SkippedExisting++
				continue
			}
		}

		pttl, _ := ttlCmds[i].Result()
		restoreTTL, skip := normalizeRestoreTTL(pttl, opts.PreserveTTL, opts.SkipExpiringUnderMS)
		if skip {
			res.SkippedExpired++
			continue
		}

		memBytes, _ := memCmds[i].Result()
		if memBytes >= opts.BigKeyThresholdBytes {
			if err := s.migrateBigKey(ctx, dst, k, srcType, restoreTTL); err != nil {
				res.FailedKeys++
			} else {
				res.BigKeysSplit++
				res.SyncedKeys++
			}
			continue
		}

		normalKeys = append(normalKeys, normalItem{key: k, ttl: restoreTTL})
	}

	if len(normalKeys) == 0 {
		return nil
	}

	// 2. 普通键走高速 Pipeline DUMP -> RESTORE
	dumpPipe := s.client.Pipeline()
	dumpCmds := make([]*goredis.StringCmd, len(normalKeys))
	for i, item := range normalKeys {
		dumpCmds[i] = dumpPipe.Dump(ctx, item.key)
	}
	_, _ = dumpPipe.Exec(ctx)

	restorePipe := dst.client.Pipeline()
	restoreCmds := make([]*goredis.StatusCmd, 0, len(normalKeys))
	for i, item := range normalKeys {
		serialized, err := dumpCmds[i].Result()
		if err != nil {
			res.SkippedExpired++
			continue
		}
		if opts.ReplaceExisting {
			restoreCmds = append(restoreCmds, restorePipe.RestoreReplace(ctx, item.key, item.ttl, serialized))
		} else {
			restoreCmds = append(restoreCmds, restorePipe.Restore(ctx, item.key, item.ttl, serialized))
		}
	}
	if len(restoreCmds) == 0 {
		return nil
	}
	_, _ = restorePipe.Exec(ctx)
	for _, cmd := range restoreCmds {
		if err := cmd.Err(); err != nil {
			res.FailedKeys++
		} else {
			res.SyncedKeys++
		}
	}
	return nil
}

// migrateBigKey 按数据类型渐进拆分搬运超阈值大键，避免单条 DUMP/RESTORE 阻塞线上 Redis 主线程
func (s *Session) migrateBigKey(ctx context.Context, dst *Session, key, keyType string, ttl time.Duration) error {
	_ = dst.client.Del(ctx, key).Err()

	switch keyType {
	case "string":
		val, err := s.client.Get(ctx, key).Bytes()
		if err != nil {
			return err
		}
		return dst.client.Set(ctx, key, val, ttl).Err()

	case "hash":
		var cursor uint64
		for {
			kv, next, err := s.client.HScan(ctx, key, cursor, "*", 500).Result()
			if err != nil {
				return err
			}
			if len(kv) >= 2 {
				args := make([]any, len(kv))
				for i, v := range kv {
					args[i] = v
				}
				if err := dst.client.HSet(ctx, key, args...).Err(); err != nil {
					return err
				}
			}
			if next == 0 {
				break
			}
			cursor = next
		}

	case "set":
		var cursor uint64
		for {
			members, next, err := s.client.SScan(ctx, key, cursor, "*", 500).Result()
			if err != nil {
				return err
			}
			if len(members) > 0 {
				args := make([]any, len(members))
				for i, v := range members {
					args[i] = v
				}
				if err := dst.client.SAdd(ctx, key, args...).Err(); err != nil {
					return err
				}
			}
			if next == 0 {
				break
			}
			cursor = next
		}

	case "zset":
		var cursor uint64
		for {
			pairs, next, err := s.client.ZScan(ctx, key, cursor, "*", 500).Result()
			if err != nil {
				return err
			}
			if len(pairs) >= 2 {
				zs := make([]goredis.Z, 0, len(pairs)/2)
				for i := 0; i+1 < len(pairs); i += 2 {
					score, _ := strconv.ParseFloat(pairs[i+1], 64)
					zs = append(zs, goredis.Z{Score: score, Member: pairs[i]})
				}
				if err := dst.client.ZAdd(ctx, key, zs...).Err(); err != nil {
					return err
				}
			}
			if next == 0 {
				break
			}
			cursor = next
		}

	case "list":
		const pageSize int64 = 500
		for offset := int64(0); ; offset += pageSize {
			items, err := s.client.LRange(ctx, key, offset, offset+pageSize-1).Result()
			if err != nil {
				return err
			}
			if len(items) == 0 {
				break
			}
			args := make([]any, len(items))
			for i, v := range items {
				args[i] = v
			}
			if err := dst.client.RPush(ctx, key, args...).Err(); err != nil {
				return err
			}
			if int64(len(items)) < pageSize {
				break
			}
		}

	default:
		serialized, err := s.client.Dump(ctx, key).Result()
		if err != nil {
			return err
		}
		return dst.client.RestoreReplace(ctx, key, ttl, serialized).Err()
	}

	if ttl > 0 {
		return dst.client.PExpire(ctx, key, ttl).Err()
	}
	return nil
}
