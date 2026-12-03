package syncer

import (
	"fmt"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type DiffStats struct {
	SrcRows  int64
	DstRows  int64
	Inserted int64
	Updated  int64
	Deleted  int64
}

// MergeDiffChunk 在 O(1) 内存占用下对源/目标有序行流做双指针 Merge Join Diff，
// 每累计满 batchSize 条变更即刻回调 onBatch 落库，避免大表撑爆内存。
func MergeDiffChunk(
	srcIter, dstIter driver.RowIterator,
	pkIndices []int,
	colNames []string,
	allowDelete bool,
	batchSize int,
	onBatch func(batch []model.RowChange) error,
) (DiffStats, error) {
	if batchSize <= 0 {
		batchSize = 1000
	}
	var stats DiffStats
	batch := make([]model.RowChange, 0, batchSize)

	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := onBatch(batch); err != nil {
			return err
		}
		batch = batch[:0]
		return nil
	}

	readRow := func(it driver.RowIterator) ([]any, bool, error) {
		if !it.Next() {
			if err := it.Err(); err != nil {
				return nil, false, err
			}
			return nil, false, nil
		}
		vals, err := it.Values()
		if err != nil {
			return nil, false, err
		}
		copied := make([]any, len(vals))
		copy(copied, vals)
		return copied, true, nil
	}

	srcRow, hasSrc, err := readRow(srcIter)
	if err != nil {
		return stats, fmt.Errorf("读取源分片失败: %w", err)
	}
	dstRow, hasDst, err := readRow(dstIter)
	if err != nil {
		return stats, fmt.Errorf("读取目标分片失败: %w", err)
	}

	for hasSrc || hasDst {
		switch {
		case hasSrc && !hasDst:
			stats.SrcRows++
			stats.Inserted++
			batch = append(batch, buildRowChange("INSERT", srcRow, pkIndices, colNames))
			srcRow, hasSrc, err = readRow(srcIter)
			if err != nil {
				return stats, err
			}
		case !hasSrc && hasDst:
			stats.DstRows++
			if allowDelete {
				stats.Deleted++
				batch = append(batch, buildRowChange("DELETE", dstRow, pkIndices, colNames))
			}
			dstRow, hasDst, err = readRow(dstIter)
			if err != nil {
				return stats, err
			}
		default:
			cmp := ComparePK(extractPK(srcRow, pkIndices), extractPK(dstRow, pkIndices))
			switch {
			case cmp < 0:
				stats.SrcRows++
				stats.Inserted++
				batch = append(batch, buildRowChange("INSERT", srcRow, pkIndices, colNames))
				srcRow, hasSrc, err = readRow(srcIter)
				if err != nil {
					return stats, err
				}
			case cmp > 0:
				stats.DstRows++
				if allowDelete {
					stats.Deleted++
					batch = append(batch, buildRowChange("DELETE", dstRow, pkIndices, colNames))
				}
				dstRow, hasDst, err = readRow(dstIter)
				if err != nil {
					return stats, err
				}
			default:
				stats.SrcRows++
				stats.DstRows++
				if !RowsEqual(srcRow, dstRow) {
					stats.Updated++
					batch = append(batch, buildRowChange("UPDATE", srcRow, pkIndices, colNames))
				}
				srcRow, hasSrc, err = readRow(srcIter)
				if err != nil {
					return stats, err
				}
				dstRow, hasDst, err = readRow(dstIter)
				if err != nil {
					return stats, err
				}
			}
		}

		if len(batch) >= batchSize {
			if err := flush(); err != nil {
				return stats, err
			}
		}
	}

	if err := flush(); err != nil {
		return stats, err
	}
	return stats, nil
}

// ComputeStreamDigest 供「省源库 CPU 模式」在引擎侧流式计算分片双摘要（COUNT + XOR + SUM）
func ComputeStreamDigest(iter driver.RowIterator) (string, int64, error) {
	var count int64
	var xorHash, sumHash uint64
	for iter.Next() {
		vals, err := iter.Values()
		if err != nil {
			return "", count, err
		}
		h := HashRow(vals)
		xorHash ^= h
		sumHash += h
		count++
	}
	if err := iter.Err(); err != nil {
		return "", count, err
	}
	return FormatDigest(count, xorHash, sumHash), count, nil
}

func extractPK(row []any, pkIndices []int) []any {
	pk := make([]any, len(pkIndices))
	for i, idx := range pkIndices {
		pk[i] = row[idx]
	}
	return pk
}

func buildRowChange(op string, row []any, pkIndices []int, colNames []string) model.RowChange {
	rc := model.RowChange{
		Op: op,
		PK: extractPK(row, pkIndices),
	}
	if op != "DELETE" {
		vals := make(map[string]any, len(colNames))
		for i, name := range colNames {
			vals[name] = row[i]
		}
		rc.Values = vals
	}
	return rc
}
