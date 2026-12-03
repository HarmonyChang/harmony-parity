package syncer

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/cespare/xxhash/v2"
)

// CanonicalBytes 将任意数据库列值规范化为确定性字节流，严格区分 NULL 与空字符串。
func CanonicalBytes(v any) (isNull bool, data []byte) {
	if v == nil {
		return true, nil
	}
	switch x := v.(type) {
	case []byte:
		return false, x
	case string:
		return false, []byte(x)
	case bool:
		if x {
			return false, []byte("1")
		}
		return false, []byte("0")
	case int:
		return false, []byte(strconv.FormatInt(int64(x), 10))
	case int8:
		return false, []byte(strconv.FormatInt(int64(x), 10))
	case int16:
		return false, []byte(strconv.FormatInt(int64(x), 10))
	case int32:
		return false, []byte(strconv.FormatInt(int64(x), 10))
	case int64:
		return false, []byte(strconv.FormatInt(x, 10))
	case uint:
		return false, []byte(strconv.FormatUint(uint64(x), 10))
	case uint8:
		return false, []byte(strconv.FormatUint(uint64(x), 10))
	case uint16:
		return false, []byte(strconv.FormatUint(uint64(x), 10))
	case uint32:
		return false, []byte(strconv.FormatUint(uint64(x), 10))
	case uint64:
		return false, []byte(strconv.FormatUint(x, 10))
	case float32:
		return false, []byte(strconv.FormatFloat(float64(x), 'f', -1, 32))
	case float64:
		return false, []byte(strconv.FormatFloat(x, 'f', -1, 64))
	case time.Time:
		return false, []byte(x.UTC().Format(time.RFC3339Nano))
	default:
		return false, []byte(fmt.Sprint(v))
	}
}

// HashRow 计算单行抗边界碰撞的 64 位 xxHash 摘要：
// 每列先写入 NULL 标志位（0x00 / 0x01）+ 4 字节大端长度 + 规范化内容，杜绝 NULL/空串碰撞和跨列拼接碰撞。
func HashRow(values []any) uint64 {
	d := xxhash.New()
	var lenBuf [4]byte
	for _, v := range values {
		isNull, b := CanonicalBytes(v)
		if isNull {
			_, _ = d.Write([]byte{0x00})
			continue
		}
		_, _ = d.Write([]byte{0x01})
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(b)))
		_, _ = d.Write(lenBuf[:])
		_, _ = d.Write(b)
	}
	return d.Sum64()
}

// RowsEqual 逐列按规范化语义精确判断两行是否一致
func RowsEqual(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		nullA, bytesA := CanonicalBytes(a[i])
		nullB, bytesB := CanonicalBytes(b[i])
		if nullA != nullB {
			return false
		}
		if !nullA && !bytes.Equal(bytesA, bytesB) {
			return false
		}
	}
	return true
}

// ComparePK 按主键列顺序比较两条记录的主键大小，供流式归并 Diff 使用
func ComparePK(a, b []any) int {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if cmp := compareScalar(a[i], b[i]); cmp != 0 {
			return cmp
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func compareScalar(a, b any) int {
	if a == nil && b == nil {
		return 0
	}
	if a == nil {
		return -1
	}
	if b == nil {
		return 1
	}

	if ia, okA := toInt64(a); okA {
		if ib, okB := toInt64(b); okB {
			switch {
			case ia < ib:
				return -1
			case ia > ib:
				return 1
			default:
				return 0
			}
		}
	}
	if ua, okA := toUint64(a); okA {
		if ub, okB := toUint64(b); okB {
			switch {
			case ua < ub:
				return -1
			case ua > ub:
				return 1
			default:
				return 0
			}
		}
	}
	if ta, okA := a.(time.Time); okA {
		if tb, okB := b.(time.Time); okB {
			switch {
			case ta.Before(tb):
				return -1
			case ta.After(tb):
				return 1
			default:
				return 0
			}
		}
	}

	_, ba := CanonicalBytes(a)
	_, bb := CanonicalBytes(b)
	return bytes.Compare(ba, bb)
}

func toInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case int:
		return int64(x), true
	case int8:
		return int64(x), true
	case int16:
		return int64(x), true
	case int32:
		return int64(x), true
	case int64:
		return x, true
	case []byte:
		if n, err := strconv.ParseInt(strings.TrimSpace(string(x)), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func toUint64(v any) (uint64, bool) {
	switch x := v.(type) {
	case uint:
		return uint64(x), true
	case uint8:
		return uint64(x), true
	case uint16:
		return uint64(x), true
	case uint32:
		return uint64(x), true
	case uint64:
		return x, true
	}
	return 0, false
}

// FormatDigest 将 (rowCount, xorHash, sumHash) 组合格式化为可持久化的紧凑校验串
func FormatDigest(count int64, xorHash, sumHash uint64) string {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[0:8], xorHash)
	binary.BigEndian.PutUint64(buf[8:16], sumHash)
	return fmt.Sprintf("%d:%s", count, hex.EncodeToString(buf[:]))
}
