package schema

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type DiffOptions struct {
	IgnoreAutoIncrement bool
	IgnoreComments      bool
	IgnoreCollation     bool
}

var mysqlIntDisplayWidthRe = regexp.MustCompile(`(?i)\b(tinyint|smallint|mediumint|int|integer|bigint)\(\d+\)`)

// DiffSchemas 基于统一 SchemaIR 计算同构结构差异，并按外键 DAG 拓扑排序与风险分级渲染目标方言 DDL，
// 同时输出表级与字段级详细对照模型供前端可视化比对。
func DiffSchemas(src, dst *model.SchemaIR, opts DiffOptions) *model.SchemaDiff {
	diff := &model.SchemaDiff{
		Dialect:    src.Dialect,
		Statements: make([]model.DDLStatement, 0),
		Tables:     make([]model.TableDiff, 0),
	}

	srcTables := make(map[string]model.TableIR, len(src.Tables))
	for _, t := range src.Tables {
		srcTables[t.Name] = t
	}
	dstTables := make(map[string]model.TableIR, len(dst.Tables))
	for _, t := range dst.Tables {
		dstTables[t.Name] = t
	}

	seq := 0
	nextID := func() string {
		seq++
		return fmt.Sprintf("ddl-%04d", seq)
	}

	tableDiffMap := make(map[string]*model.TableDiff, len(srcTables)+len(dstTables))

	// 1. 新增表：按外键 DAG 拓扑排序；遇到循环外键引用时自动拆分为先建表、后补 ADD CONSTRAINT
	added := make([]model.TableIR, 0)
	for _, t := range src.Tables {
		if _, ok := dstTables[t.Name]; !ok {
			added = append(added, t)
		}
	}
	orderedAdded, deferredFKs := topoSortTables(added, false)
	for _, t := range orderedAdded {
		tableCopy := t
		if _, hasDeferred := deferredFKs[t.Name]; hasDeferred {
			tableCopy.ForeignKeys = nil
		}
		stmtID := nextID()
		sqlText := renderCreateTable(src.Dialect, tableCopy, opts)
		diff.Statements = append(diff.Statements, model.DDLStatement{
			ID:         stmtID,
			TableName:  t.Name,
			ObjectName: t.Name,
			Action:     "ADD",
			RiskLevel:  model.RiskSafe,
			SQL:        sqlText,
			Reason:     "目标库缺失该表，按外键依赖顺序新建",
			Checked:    true,
		})

		td := buildWholeTableDiff(src.Dialect, t, true, stmtID, opts)
		tableDiffMap[t.Name] = td
	}
	// 补发循环依赖拆解出的外键
	deferredNames := make([]string, 0, len(deferredFKs))
	for name := range deferredFKs {
		deferredNames = append(deferredNames, name)
	}
	sort.Strings(deferredNames)
	for _, name := range deferredNames {
		for _, fk := range deferredFKs[name] {
			stmtID := nextID()
			diff.Statements = append(diff.Statements, model.DDLStatement{
				ID:         stmtID,
				TableName:  name,
				ObjectName: name + "." + fk.Name,
				Action:     "ADD",
				RiskLevel:  model.RiskSafe,
				SQL:        renderAddForeignKey(src.Dialect, name, fk),
				Reason:     "循环外键依赖拆解：建表完成后补建外键约束",
				Checked:    true,
			})
			if td, ok := tableDiffMap[name]; ok {
				td.StatementIDs = append(td.StatementIDs, stmtID)
				for i := range td.FKDiffs {
					if td.FKDiffs[i].FKName == fk.Name {
						td.FKDiffs[i].StatementID = stmtID
					}
				}
			}
		}
	}

	// 2. 共有表：逐表比对列、主键、索引、外键（保留结构一致的表供界面按需查看）
	commonNames := make([]string, 0)
	for name := range srcTables {
		if _, ok := dstTables[name]; ok {
			commonNames = append(commonNames, name)
		}
	}
	sort.Strings(commonNames)
	for _, name := range commonNames {
		stmts, td := diffTableDetailed(src.Dialect, srcTables[name], dstTables[name], opts, nextID)
		diff.Statements = append(diff.Statements, stmts...)
		tableDiffMap[name] = td
	}

	// 3. 删除表：逆拓扑排序（先删子表再删父表），默认 DANGEROUS 且不勾选
	dropped := make([]model.TableIR, 0)
	for _, t := range dst.Tables {
		if _, ok := srcTables[t.Name]; !ok {
			dropped = append(dropped, t)
		}
	}
	orderedDropped, _ := topoSortTables(dropped, true)
	for _, t := range orderedDropped {
		stmtID := nextID()
		diff.Statements = append(diff.Statements, model.DDLStatement{
			ID:         stmtID,
			TableName:  t.Name,
			ObjectName: t.Name,
			Action:     "DROP",
			RiskLevel:  model.RiskDangerous,
			SQL:        fmt.Sprintf("DROP TABLE %s;", quoteIdent(src.Dialect, t.Name)),
			Reason:     "源库不存在该表，删除将清空整表数据，默认取消勾选",
			Checked:    false,
		})
		tableDiffMap[t.Name] = buildWholeTableDiff(src.Dialect, t, false, stmtID, opts)
	}

	// 4. 整理表级对比视图并按 状态优先级 (ADD -> MODIFY -> DROP -> SAME) + 表名排序
	for _, td := range tableDiffMap {
		diff.Tables = append(diff.Tables, *td)
	}
	sort.Slice(diff.Tables, func(i, j int) bool {
		pi, pj := tableStatusOrder(diff.Tables[i].Status), tableStatusOrder(diff.Tables[j].Status)
		if pi != pj {
			return pi < pj
		}
		return diff.Tables[i].TableName < diff.Tables[j].TableName
	})

	return diff
}

func tableStatusOrder(status string) int {
	switch status {
	case "ADD":
		return 0
	case "MODIFY":
		return 1
	case "DROP":
		return 2
	default:
		return 3
	}
}

func riskWeight(r model.RiskLevel) int {
	switch r {
	case model.RiskDangerous:
		return 3
	case model.RiskWarn:
		return 2
	default:
		return 1
	}
}

func buildWholeTableDiff(d model.Dialect, t model.TableIR, isAdd bool, stmtID string, opts DiffOptions) *model.TableDiff {
	td := &model.TableDiff{
		TableName:    t.Name,
		ColumnDiffs:  make([]model.ColumnDiff, 0, len(t.Columns)),
		IndexDiffs:   make([]model.IndexDiff, 0, len(t.Indexes)),
		FKDiffs:      make([]model.ForeignKeyDiff, 0, len(t.ForeignKeys)),
		StatementIDs: []string{stmtID},
	}
	fullDDL := renderCreateTable(d, t, opts)
	if isAdd {
		td.Status = "ADD"
		td.MaxRisk = model.RiskSafe
		td.SourceDDL = fullDDL
		td.SourcePK = append([]string(nil), t.PrimaryKey...)
		for _, c := range t.Columns {
			cp := c
			td.ColumnDiffs = append(td.ColumnDiffs, model.ColumnDiff{
				ColumnName: c.Name,
				Status:     "ADD",
				RiskLevel:  model.RiskSafe,
				Source:     &cp,
			})
		}
		for _, idx := range t.Indexes {
			cp := idx
			td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
				IndexName: idx.Name,
				Status:    "ADD",
				RiskLevel: model.RiskSafe,
				Source:    &cp,
			})
		}
		for _, fk := range t.ForeignKeys {
			cp := fk
			td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
				FKName:    fk.Name,
				Status:    "ADD",
				RiskLevel: model.RiskSafe,
				Source:    &cp,
			})
		}
	} else {
		td.Status = "DROP"
		td.MaxRisk = model.RiskDangerous
		td.TargetDDL = fullDDL
		td.TargetPK = append([]string(nil), t.PrimaryKey...)
		for _, c := range t.Columns {
			cp := c
			td.ColumnDiffs = append(td.ColumnDiffs, model.ColumnDiff{
				ColumnName: c.Name,
				Status:     "DROP",
				RiskLevel:  model.RiskDangerous,
				Target:     &cp,
			})
		}
		for _, idx := range t.Indexes {
			cp := idx
			td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
				IndexName: idx.Name,
				Status:    "DROP",
				RiskLevel: model.RiskDangerous,
				Target:    &cp,
			})
		}
		for _, fk := range t.ForeignKeys {
			cp := fk
			td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
				FKName:    fk.Name,
				Status:    "DROP",
				RiskLevel: model.RiskDangerous,
				Target:    &cp,
			})
		}
	}
	return td
}

func diffTableDetailed(d model.Dialect, src, dst model.TableIR, opts DiffOptions, nextID func() string) ([]model.DDLStatement, *model.TableDiff) {
	out := make([]model.DDLStatement, 0)
	td := &model.TableDiff{
		TableName:    src.Name,
		Status:       "SAME",
		MaxRisk:      model.RiskSafe,
		SourceDDL:    renderCreateTable(d, src, opts),
		TargetDDL:    renderCreateTable(d, dst, opts),
		SourcePK:     append([]string(nil), src.PrimaryKey...),
		TargetPK:     append([]string(nil), dst.PrimaryKey...),
		ColumnDiffs:  make([]model.ColumnDiff, 0, len(src.Columns)+len(dst.Columns)),
		IndexDiffs:   make([]model.IndexDiff, 0, len(src.Indexes)+len(dst.Indexes)),
		FKDiffs:      make([]model.ForeignKeyDiff, 0, len(src.ForeignKeys)+len(dst.ForeignKeys)),
		StatementIDs: make([]string, 0),
	}

	addStmt := func(stmt model.DDLStatement) string {
		stmt.TableName = src.Name
		out = append(out, stmt)
		td.StatementIDs = append(td.StatementIDs, stmt.ID)
		td.Status = "MODIFY"
		if riskWeight(stmt.RiskLevel) > riskWeight(td.MaxRisk) {
			td.MaxRisk = stmt.RiskLevel
		}
		return stmt.ID
	}

	srcCols := make(map[string]model.ColumnIR, len(src.Columns))
	for _, c := range src.Columns {
		srcCols[c.Name] = c
	}
	dstCols := make(map[string]model.ColumnIR, len(dst.Columns))
	for _, c := range dst.Columns {
		dstCols[c.Name] = c
	}

	colDiffByName := make(map[string]model.ColumnDiff, len(src.Columns)+len(dst.Columns))

	// 2.1 新增列
	for _, sc := range src.Columns {
		if _, ok := dstCols[sc.Name]; ok {
			continue
		}
		risk := model.RiskSafe
		checked := true
		reason := "新增列，无历史数据破坏风险"
		if !sc.Nullable && sc.DefaultValue == "" && !sc.AutoIncrement && !sc.Generated {
			risk = model.RiskDangerous
			checked = false
			reason = "新增 NOT NULL 且无默认值的列，若目标表已有数据将执行失败，默认取消勾选"
		}
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + "." + sc.Name,
			Action:     "ADD",
			RiskLevel:  risk,
			SQL:        renderAddColumn(d, src.Name, sc, opts),
			Reason:     reason,
			Checked:    checked,
		})
		scCopy := sc
		colDiffByName[sc.Name] = model.ColumnDiff{
			ColumnName:  sc.Name,
			Status:      "ADD",
			RiskLevel:   risk,
			StatementID: stmtID,
			Source:      &scCopy,
		}
	}

	// 2.2 修改列 & 保留一致列
	for _, sc := range src.Columns {
		dc, ok := dstCols[sc.Name]
		if !ok {
			continue
		}
		scCopy, dcCopy := sc, dc
		changedFields := columnDiffFields(d, sc, dc, opts)
		if len(changedFields) == 0 {
			colDiffByName[sc.Name] = model.ColumnDiff{
				ColumnName: sc.Name,
				Status:     "SAME",
				Source:     &scCopy,
				Target:     &dcCopy,
			}
			continue
		}
		risk, checked, reason := classifyColumnChange(d, sc, dc)
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + "." + sc.Name,
			Action:     "MODIFY",
			RiskLevel:  risk,
			SQL:        renderModifyColumn(d, src.Name, sc, dc, opts),
			Reason:     reason,
			Checked:    checked,
		})
		colDiffByName[sc.Name] = model.ColumnDiff{
			ColumnName:    sc.Name,
			Status:        "MODIFY",
			ChangedFields: changedFields,
			RiskLevel:     risk,
			StatementID:   stmtID,
			Source:        &scCopy,
			Target:        &dcCopy,
		}
	}

	// 2.3 删除列（DANGEROUS，默认不勾选）
	for _, dc := range dst.Columns {
		if _, ok := srcCols[dc.Name]; ok {
			continue
		}
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + "." + dc.Name,
			Action:     "DROP",
			RiskLevel:  model.RiskDangerous,
			SQL:        fmt.Sprintf("ALTER TABLE %s DROP COLUMN %s;", quoteIdent(d, src.Name), quoteIdent(d, dc.Name)),
			Reason:     "删除列将永久丢弃该列数据，默认取消勾选",
			Checked:    false,
		})
		dcCopy := dc
		colDiffByName[dc.Name] = model.ColumnDiff{
			ColumnName:  dc.Name,
			Status:      "DROP",
			RiskLevel:   model.RiskDangerous,
			StatementID: stmtID,
			Target:      &dcCopy,
		}
	}

	// 按源表字段定义顺序 + 目标独有列顺序排列 ColumnDiffs，贴近 Navicat 查看习惯
	for _, sc := range src.Columns {
		if cd, ok := colDiffByName[sc.Name]; ok {
			td.ColumnDiffs = append(td.ColumnDiffs, cd)
		}
	}
	for _, dc := range dst.Columns {
		if _, existsInSrc := srcCols[dc.Name]; !existsInSrc {
			if cd, ok := colDiffByName[dc.Name]; ok {
				td.ColumnDiffs = append(td.ColumnDiffs, cd)
			}
		}
	}

	// 2.4 主键变更（高危）
	if strings.Join(src.PrimaryKey, ",") != strings.Join(dst.PrimaryKey, ",") {
		sqlText := renderPrimaryKeyChange(d, src.Name, dst.PrimaryKey, src.PrimaryKey)
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + ".PRIMARY",
			Action:     "MODIFY",
			RiskLevel:  model.RiskDangerous,
			SQL:        sqlText,
			Reason:     "主键结构变更会锁表并影响聚簇索引与业务唯一性，默认取消勾选",
			Checked:    false,
		})
		td.PKChanged = true
		td.PKStmtID = stmtID
	}

	// 2.5 二级索引差异
	srcIdx := indexMap(src.Indexes)
	dstIdx := indexMap(dst.Indexes)
	for _, name := range sortedKeys(srcIdx) {
		si := srcIdx[name]
		siCopy := si
		di, ok := dstIdx[name]
		if !ok {
			stmtID := addStmt(model.DDLStatement{
				ID:         nextID(),
				ObjectName: src.Name + "." + si.Name,
				Action:     "ADD",
				RiskLevel:  model.RiskSafe,
				SQL:        renderCreateIndex(d, src.Name, si),
				Reason:     "新增二级索引",
				Checked:    true,
			})
			td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
				IndexName:   si.Name,
				Status:      "ADD",
				RiskLevel:   model.RiskSafe,
				StatementID: stmtID,
				Source:      &siCopy,
			})
			continue
		}
		diCopy := di
		if !indexesEqual(si, di) {
			stmtID := addStmt(model.DDLStatement{
				ID:         nextID(),
				ObjectName: src.Name + "." + si.Name,
				Action:     "MODIFY",
				RiskLevel:  model.RiskWarn,
				SQL:        renderDropIndex(d, src.Name, di) + "\n" + renderCreateIndex(d, src.Name, si),
				Reason:     "索引列或唯一性定义变化，将先删后重建",
				Checked:    true,
			})
			td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
				IndexName:   si.Name,
				Status:      "MODIFY",
				RiskLevel:   model.RiskWarn,
				StatementID: stmtID,
				Source:      &siCopy,
				Target:      &diCopy,
			})
		} else {
			td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
				IndexName: si.Name,
				Status:    "SAME",
				Source:    &siCopy,
				Target:    &diCopy,
			})
		}
	}
	for _, name := range sortedKeys(dstIdx) {
		if _, ok := srcIdx[name]; ok {
			continue
		}
		di := dstIdx[name]
		diCopy := di
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + "." + di.Name,
			Action:     "DROP",
			RiskLevel:  model.RiskWarn,
			SQL:        renderDropIndex(d, src.Name, di),
			Reason:     "目标库多余索引，删除前建议确认无慢查询依赖",
			Checked:    true,
		})
		td.IndexDiffs = append(td.IndexDiffs, model.IndexDiff{
			IndexName:   di.Name,
			Status:      "DROP",
			RiskLevel:   model.RiskWarn,
			StatementID: stmtID,
			Target:      &diCopy,
		})
	}

	// 2.6 外键差异
	srcFK := fkMap(src.ForeignKeys)
	dstFK := fkMap(dst.ForeignKeys)
	for _, name := range sortedKeys(srcFK) {
		sf := srcFK[name]
		sfCopy := sf
		df, ok := dstFK[name]
		if !ok {
			stmtID := addStmt(model.DDLStatement{
				ID:         nextID(),
				ObjectName: src.Name + "." + sf.Name,
				Action:     "ADD",
				RiskLevel:  model.RiskSafe,
				SQL:        renderAddForeignKey(d, src.Name, sf),
				Reason:     "新增外键约束",
				Checked:    true,
			})
			td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
				FKName:      sf.Name,
				Status:      "ADD",
				RiskLevel:   model.RiskSafe,
				StatementID: stmtID,
				Source:      &sfCopy,
			})
			continue
		}
		dfCopy := df
		if !fksEqual(sf, df) {
			stmtID := addStmt(model.DDLStatement{
				ID:         nextID(),
				ObjectName: src.Name + "." + sf.Name,
				Action:     "MODIFY",
				RiskLevel:  model.RiskWarn,
				SQL:        renderDropForeignKey(d, src.Name, df) + "\n" + renderAddForeignKey(d, src.Name, sf),
				Reason:     "外键引用列或级联规则变化，将先删后重建",
				Checked:    true,
			})
			td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
				FKName:      sf.Name,
				Status:      "MODIFY",
				RiskLevel:   model.RiskWarn,
				StatementID: stmtID,
				Source:      &sfCopy,
				Target:      &dfCopy,
			})
		} else {
			td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
				FKName: sf.Name,
				Status: "SAME",
				Source: &sfCopy,
				Target: &dfCopy,
			})
		}
	}
	for _, name := range sortedKeys(dstFK) {
		if _, ok := srcFK[name]; ok {
			continue
		}
		df := dstFK[name]
		dfCopy := df
		stmtID := addStmt(model.DDLStatement{
			ID:         nextID(),
			ObjectName: src.Name + "." + df.Name,
			Action:     "DROP",
			RiskLevel:  model.RiskWarn,
			SQL:        renderDropForeignKey(d, src.Name, df),
			Reason:     "移除目标库多余外键约束",
			Checked:    true,
		})
		td.FKDiffs = append(td.FKDiffs, model.ForeignKeyDiff{
			FKName:      df.Name,
			Status:      "DROP",
			RiskLevel:   model.RiskWarn,
			StatementID: stmtID,
			Target:      &dfCopy,
		})
	}

	return out, td
}

// topoSortTables 使用 Kahn 算法按外键依赖排序。
// reverse=false：父表在前、子表在后（适合 CREATE TABLE），环依赖外键会被拆进 deferredFKs。
// reverse=true：子表在前、父表在后（适合 DROP TABLE）。
func topoSortTables(tables []model.TableIR, reverse bool) ([]model.TableIR, map[string][]model.ForeignKey) {
	byName := make(map[string]model.TableIR, len(tables))
	for _, t := range tables {
		byName[t.Name] = t
	}

	inDeg := make(map[string]int, len(tables))
	adj := make(map[string][]string, len(tables))
	for _, t := range tables {
		inDeg[t.Name] = 0
	}

	for _, t := range tables {
		seenDep := make(map[string]bool)
		for _, fk := range t.ForeignKeys {
			if fk.RefTable == "" || fk.RefTable == t.Name {
				continue
			}
			if _, inSet := byName[fk.RefTable]; !inSet {
				continue
			}
			if seenDep[fk.RefTable] {
				continue
			}
			seenDep[fk.RefTable] = true
			if !reverse {
				// parent -> child
				adj[fk.RefTable] = append(adj[fk.RefTable], t.Name)
				inDeg[t.Name]++
			} else {
				// child -> parent
				adj[t.Name] = append(adj[t.Name], fk.RefTable)
				inDeg[fk.RefTable]++
			}
		}
	}

	ready := make([]string, 0)
	for name, deg := range inDeg {
		if deg == 0 {
			ready = append(ready, name)
		}
	}
	sort.Strings(ready)

	ordered := make([]model.TableIR, 0, len(tables))
	visited := make(map[string]bool, len(tables))

	for len(ready) > 0 {
		cur := ready[0]
		ready = ready[1:]
		visited[cur] = true
		ordered = append(ordered, byName[cur])

		nextNodes := adj[cur]
		sort.Strings(nextNodes)
		for _, nxt := range nextNodes {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				ready = append(ready, nxt)
			}
		}
		sort.Strings(ready)
	}

	deferred := make(map[string][]model.ForeignKey)
	if len(ordered) < len(tables) {
		// 剩余节点位于循环外键环中：按表名字典序稳定输出，并将指向环内表的外键拆出后补
		remaining := make([]string, 0, len(tables)-len(ordered))
		for _, t := range tables {
			if !visited[t.Name] {
				remaining = append(remaining, t.Name)
			}
		}
		sort.Strings(remaining)
		for _, name := range remaining {
			t := byName[name]
			ordered = append(ordered, t)
			if !reverse && len(t.ForeignKeys) > 0 {
				deferred[name] = append(deferred[name], t.ForeignKeys...)
			}
		}
	}

	return ordered, deferred
}

func normalizeColumnType(d model.Dialect, col model.ColumnIR) string {
	ct := strings.ToLower(strings.TrimSpace(col.ColumnType))
	if ct == "" {
		ct = strings.ToLower(strings.TrimSpace(col.DataType))
	}
	if d == model.DialectMySQL {
		ct = mysqlIntDisplayWidthRe.ReplaceAllString(ct, "$1")
		ct = strings.ReplaceAll(ct, "integer", "int")
	}
	if d == model.DialectPostgres {
		ct = strings.ReplaceAll(ct, "character varying", "varchar")
		ct = strings.ReplaceAll(ct, "timestamp without time zone", "timestamp")
		ct = strings.ReplaceAll(ct, "timestamp with time zone", "timestamptz")
	}
	return ct
}

func columnDiffFields(d model.Dialect, a, b model.ColumnIR, opts DiffOptions) []string {
	var changed []string
	if normalizeColumnType(d, a) != normalizeColumnType(d, b) {
		changed = append(changed, "type")
	}
	if a.Nullable != b.Nullable {
		changed = append(changed, "nullable")
	}
	if strings.TrimSpace(a.DefaultValue) != strings.TrimSpace(b.DefaultValue) {
		changed = append(changed, "default")
	}
	if !opts.IgnoreAutoIncrement && a.AutoIncrement != b.AutoIncrement {
		changed = append(changed, "auto_increment")
	}
	if !opts.IgnoreComments && strings.TrimSpace(a.Comment) != strings.TrimSpace(b.Comment) {
		changed = append(changed, "comment")
	}
	if !opts.IgnoreCollation && strings.ToLower(strings.TrimSpace(a.Collation)) != strings.ToLower(strings.TrimSpace(b.Collation)) {
		changed = append(changed, "collation")
	}
	return changed
}

func classifyColumnChange(d model.Dialect, src, dst model.ColumnIR) (model.RiskLevel, bool, string) {
	srcType := normalizeColumnType(d, src)
	dstType := normalizeColumnType(d, dst)

	if dst.Nullable && !src.Nullable && src.DefaultValue == "" {
		return model.RiskDangerous, false, "列由可空改为 NOT NULL 且无默认值，若存在 NULL 行将报错，默认取消勾选"
	}
	if srcType != dstType {
		srcBase := baseTypeName(srcType)
		dstBase := baseTypeName(dstType)
		if srcBase != dstBase {
			return model.RiskDangerous, false, fmt.Sprintf("字段类型跨族变更 (%s -> %s)，存在数据截断或转换失败风险，默认取消勾选", dstType, srcType)
		}
		return model.RiskWarn, true, fmt.Sprintf("字段类型定义变更 (%s -> %s)，建议核对精度或长度变化", dstType, srcType)
	}
	return model.RiskWarn, true, "列属性（默认值、注释或排序规则）发生变化"
}

func baseTypeName(t string) string {
	if idx := strings.IndexAny(t, "( "); idx > 0 {
		return t[:idx]
	}
	return t
}

// ---------------- Dialect DDL Renderers ----------------

func quoteIdent(d model.Dialect, name string) string {
	if d == model.DialectMySQL {
		return "`" + strings.ReplaceAll(name, "`", "``") + "`"
	}
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func quoteIdentList(d model.Dialect, names []string) string {
	quoted := make([]string, len(names))
	for i, n := range names {
		quoted[i] = quoteIdent(d, n)
	}
	return strings.Join(quoted, ", ")
}

func escapeSQLString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

func renderColumnDef(d model.Dialect, c model.ColumnIR, opts DiffOptions) string {
	colType := c.ColumnType
	if colType == "" {
		colType = c.DataType
	}
	var b strings.Builder
	b.WriteString(quoteIdent(d, c.Name))
	b.WriteByte(' ')
	b.WriteString(colType)
	if !opts.IgnoreCollation && c.Collation != "" && d == model.DialectMySQL {
		b.WriteString(" COLLATE ")
		b.WriteString(c.Collation)
	}
	if !c.Nullable {
		b.WriteString(" NOT NULL")
	} else if d == model.DialectMySQL {
		b.WriteString(" NULL")
	}
	if c.DefaultValue != "" {
		b.WriteString(" DEFAULT ")
		b.WriteString(c.DefaultValue)
	}
	if c.AutoIncrement && d == model.DialectMySQL {
		b.WriteString(" AUTO_INCREMENT")
	}
	if !opts.IgnoreComments && c.Comment != "" && d == model.DialectMySQL {
		b.WriteString(" COMMENT ")
		b.WriteString(escapeSQLString(c.Comment))
	}
	return b.String()
}

func renderCreateTable(d model.Dialect, t model.TableIR, opts DiffOptions) string {
	lines := make([]string, 0, len(t.Columns)+len(t.Indexes)+len(t.ForeignKeys)+1)
	for _, c := range t.Columns {
		lines = append(lines, "  "+renderColumnDef(d, c, opts))
	}
	if len(t.PrimaryKey) > 0 {
		lines = append(lines, fmt.Sprintf("  PRIMARY KEY (%s)", quoteIdentList(d, t.PrimaryKey)))
	}
	if d == model.DialectMySQL {
		for _, idx := range t.Indexes {
			prefix := "KEY"
			if idx.Unique {
				prefix = "UNIQUE KEY"
			}
			lines = append(lines, fmt.Sprintf("  %s %s (%s)", prefix, quoteIdent(d, idx.Name), quoteIdentList(d, idx.Columns)))
		}
	}
	for _, fk := range t.ForeignKeys {
		fkLine := fmt.Sprintf("  CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
			quoteIdent(d, fk.Name),
			quoteIdentList(d, fk.Columns),
			quoteIdent(d, fk.RefTable),
			quoteIdentList(d, fk.RefColumns),
		)
		if fk.OnDelete != "" && !strings.EqualFold(fk.OnDelete, "NO ACTION") {
			fkLine += " ON DELETE " + fk.OnDelete
		}
		if fk.OnUpdate != "" && !strings.EqualFold(fk.OnUpdate, "NO ACTION") {
			fkLine += " ON UPDATE " + fk.OnUpdate
		}
		lines = append(lines, fkLine)
	}

	var b strings.Builder
	b.WriteString(fmt.Sprintf("CREATE TABLE %s (\n%s\n)", quoteIdent(d, t.Name), strings.Join(lines, ",\n")))
	if d == model.DialectMySQL && !opts.IgnoreComments && t.Comment != "" {
		b.WriteString(" COMMENT=")
		b.WriteString(escapeSQLString(t.Comment))
	}
	b.WriteString(";")

	// PostgreSQL 与 Oracle 的二级索引及表/列注释在 CREATE TABLE 之后追加独立语句
	if d == model.DialectPostgres || d == model.DialectOracle {
		for _, idx := range t.Indexes {
			b.WriteByte('\n')
			b.WriteString(renderCreateIndex(d, t.Name, idx))
		}
		if !opts.IgnoreComments && t.Comment != "" {
			b.WriteString(fmt.Sprintf("\nCOMMENT ON TABLE %s IS %s;", quoteIdent(d, t.Name), escapeSQLString(t.Comment)))
		}
		if !opts.IgnoreComments {
			for _, c := range t.Columns {
				if c.Comment != "" {
					b.WriteString(fmt.Sprintf("\nCOMMENT ON COLUMN %s.%s IS %s;", quoteIdent(d, t.Name), quoteIdent(d, c.Name), escapeSQLString(c.Comment)))
				}
			}
		}
	}

	return b.String()
}

func renderAddColumn(d model.Dialect, table string, c model.ColumnIR, opts DiffOptions) string {
	if d == model.DialectOracle {
		// Oracle 语法严禁写 ADD COLUMN（会报 ORA-00904），必须使用 ALTER TABLE "T" ADD ("COL" TYPE ...)
		stmt := fmt.Sprintf("ALTER TABLE %s ADD (%s);", quoteIdent(d, table), renderColumnDef(d, c, opts))
		if !opts.IgnoreComments && c.Comment != "" {
			stmt += fmt.Sprintf("\nCOMMENT ON COLUMN %s.%s IS %s;", quoteIdent(d, table), quoteIdent(d, c.Name), escapeSQLString(c.Comment))
		}
		return stmt
	}
	stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s;", quoteIdent(d, table), renderColumnDef(d, c, opts))
	if d == model.DialectPostgres && !opts.IgnoreComments && c.Comment != "" {
		stmt += fmt.Sprintf("\nCOMMENT ON COLUMN %s.%s IS %s;", quoteIdent(d, table), quoteIdent(d, c.Name), escapeSQLString(c.Comment))
	}
	return stmt
}

func renderModifyColumn(d model.Dialect, table string, src, dst model.ColumnIR, opts DiffOptions) string {
	if d == model.DialectMySQL {
		return fmt.Sprintf("ALTER TABLE %s MODIFY COLUMN %s;", quoteIdent(d, table), renderColumnDef(d, src, opts))
	}
	if d == model.DialectOracle {
		// Oracle 仅在可空性确实变更时才输出 NULL / NOT NULL，规避 ORA-01442 与 ORA-01451
		colType := src.ColumnType
		if colType == "" {
			colType = src.DataType
		}
		var def strings.Builder
		def.WriteString(quoteIdent(d, src.Name))
		def.WriteByte(' ')
		def.WriteString(colType)
		if strings.TrimSpace(src.DefaultValue) != strings.TrimSpace(dst.DefaultValue) {
			if src.DefaultValue == "" {
				def.WriteString(" DEFAULT NULL")
			} else {
				def.WriteString(" DEFAULT ")
				def.WriteString(src.DefaultValue)
			}
		}
		if src.Nullable != dst.Nullable {
			if src.Nullable {
				def.WriteString(" NULL")
			} else {
				def.WriteString(" NOT NULL")
			}
		}
		parts := []string{fmt.Sprintf("ALTER TABLE %s MODIFY (%s);", quoteIdent(d, table), def.String())}
		if !opts.IgnoreComments && strings.TrimSpace(src.Comment) != strings.TrimSpace(dst.Comment) {
			parts = append(parts, fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", quoteIdent(d, table), quoteIdent(d, src.Name), escapeSQLString(src.Comment)))
		}
		return strings.Join(parts, "\n")
	}
	// PostgreSQL 分项生成精准 ALTER COLUMN 子句
	actions := make([]string, 0)
	colQ := quoteIdent(d, src.Name)
	if normalizeColumnType(d, src) != normalizeColumnType(d, dst) {
		colType := src.ColumnType
		if colType == "" {
			colType = src.DataType
		}
		actions = append(actions, fmt.Sprintf("ALTER COLUMN %s TYPE %s", colQ, colType))
	}
	if src.Nullable != dst.Nullable {
		if src.Nullable {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP NOT NULL", colQ))
		} else {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET NOT NULL", colQ))
		}
	}
	if strings.TrimSpace(src.DefaultValue) != strings.TrimSpace(dst.DefaultValue) {
		if src.DefaultValue == "" {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s DROP DEFAULT", colQ))
		} else {
			actions = append(actions, fmt.Sprintf("ALTER COLUMN %s SET DEFAULT %s", colQ, src.DefaultValue))
		}
	}

	var parts []string
	if len(actions) > 0 {
		parts = append(parts, fmt.Sprintf("ALTER TABLE %s %s;", quoteIdent(d, table), strings.Join(actions, ", ")))
	}
	if !opts.IgnoreComments && strings.TrimSpace(src.Comment) != strings.TrimSpace(dst.Comment) {
		parts = append(parts, fmt.Sprintf("COMMENT ON COLUMN %s.%s IS %s;", quoteIdent(d, table), colQ, escapeSQLString(src.Comment)))
	}
	return strings.Join(parts, "\n")
}

func renderPrimaryKeyChange(d model.Dialect, table string, oldPK, newPK []string) string {
	var parts []string
	if len(oldPK) > 0 {
		if d == model.DialectMySQL || d == model.DialectOracle {
			parts = append(parts, fmt.Sprintf("ALTER TABLE %s DROP PRIMARY KEY;", quoteIdent(d, table)))
		} else {
			parts = append(parts, fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", quoteIdent(d, table), quoteIdent(d, table+"_pkey")))
		}
	}
	if len(newPK) > 0 {
		parts = append(parts, fmt.Sprintf("ALTER TABLE %s ADD PRIMARY KEY (%s);", quoteIdent(d, table), quoteIdentList(d, newPK)))
	}
	return strings.Join(parts, "\n")
}

func renderCreateIndex(d model.Dialect, table string, idx model.IndexIR) string {
	unique := ""
	if idx.Unique {
		unique = "UNIQUE "
	}
	return fmt.Sprintf("CREATE %sINDEX %s ON %s (%s);",
		unique, quoteIdent(d, idx.Name), quoteIdent(d, table), quoteIdentList(d, idx.Columns))
}

func renderDropIndex(d model.Dialect, table string, idx model.IndexIR) string {
	if d == model.DialectMySQL {
		return fmt.Sprintf("DROP INDEX %s ON %s;", quoteIdent(d, idx.Name), quoteIdent(d, table))
	}
	if d == model.DialectOracle {
		return fmt.Sprintf("DROP INDEX %s;", quoteIdent(d, idx.Name))
	}
	return fmt.Sprintf("DROP INDEX IF EXISTS %s;", quoteIdent(d, idx.Name))
}

func renderAddForeignKey(d model.Dialect, table string, fk model.ForeignKey) string {
	stmt := fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s FOREIGN KEY (%s) REFERENCES %s (%s)",
		quoteIdent(d, table),
		quoteIdent(d, fk.Name),
		quoteIdentList(d, fk.Columns),
		quoteIdent(d, fk.RefTable),
		quoteIdentList(d, fk.RefColumns),
	)
	if fk.OnDelete != "" && !strings.EqualFold(fk.OnDelete, "NO ACTION") {
		stmt += " ON DELETE " + fk.OnDelete
	}
	if fk.OnUpdate != "" && !strings.EqualFold(fk.OnUpdate, "NO ACTION") {
		stmt += " ON UPDATE " + fk.OnUpdate
	}
	return stmt + ";"
}

func renderDropForeignKey(d model.Dialect, table string, fk model.ForeignKey) string {
	if d == model.DialectMySQL {
		return fmt.Sprintf("ALTER TABLE %s DROP FOREIGN KEY %s;", quoteIdent(d, table), quoteIdent(d, fk.Name))
	}
	return fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s;", quoteIdent(d, table), quoteIdent(d, fk.Name))
}

func indexMap(items []model.IndexIR) map[string]model.IndexIR {
	m := make(map[string]model.IndexIR, len(items))
	for _, it := range items {
		m[it.Name] = it
	}
	return m
}

func fkMap(items []model.ForeignKey) map[string]model.ForeignKey {
	m := make(map[string]model.ForeignKey, len(items))
	for _, it := range items {
		m[it.Name] = it
	}
	return m
}

func indexesEqual(a, b model.IndexIR) bool {
	return a.Unique == b.Unique && strings.Join(a.Columns, ",") == strings.Join(b.Columns, ",")
}

func fksEqual(a, b model.ForeignKey) bool {
	return a.RefTable == b.RefTable &&
		strings.Join(a.Columns, ",") == strings.Join(b.Columns, ",") &&
		strings.Join(a.RefColumns, ",") == strings.Join(b.RefColumns, ",") &&
		strings.EqualFold(a.OnDelete, b.OnDelete) &&
		strings.EqualFold(a.OnUpdate, b.OnUpdate)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
