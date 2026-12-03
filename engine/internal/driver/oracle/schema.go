package oracle

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func quoteOracle(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func qualifiedOracleTable(ref driver.TableRef) string {
	if ref.Schema != "" {
		return quoteOracle(strings.ToUpper(ref.Schema)) + "." + quoteOracle(ref.Table)
	}
	return quoteOracle(ref.Table)
}

func (s *Session) ListSchemas(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT USERNAME
FROM ALL_USERS
WHERE USERNAME NOT IN (
	'SYS','SYSTEM','SYSAUX','OUTLN','XDB','CTXSYS','MDSYS','WMSYS','EXFSYS',
	'DBSNMP','ORDSYS','ORDDATA','AUDSYS','GSMADMIN_INTERNAL','LBACSYS',
	'OJVMSYS','OLAPSYS','DVSYS','APPQOSSYS','ANONYMOUS','XS$NULL','DBSFWUSER',
	'REMOTE_SCHEDULER_AGENT','SYSBACKUP','SYSDG','SYSKM','SYSRAC','SYS$UMF'
) AND USERNAME NOT LIKE 'APEX_%'
ORDER BY USERNAME`)
	if err != nil {
		// 权限受限时回退返回当前登录用户 Schema
		var curUser string
		if fbErr := s.db.QueryRowContext(ctx, `SELECT USER FROM DUAL`).Scan(&curUser); fbErr != nil {
			return nil, fmt.Errorf("查询 Oracle Schema 列表失败: %w", err)
		}
		return []string{curUser}, nil
	}
	defer rows.Close()

	out := make([]string, 0)
	for rows.Next() {
		var u string
		if err := rows.Scan(&u); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// InspectSchema 使用 4 条批量 ALL_* 数据字典查询一次性抽取 Oracle Schema 元数据，零 N+1
func (s *Session) InspectSchema(ctx context.Context, owner string, opts driver.InspectOpts) (*model.SchemaIR, error) {
	owner = strings.ToUpper(strings.TrimSpace(owner))
	if owner == "" {
		_ = s.db.QueryRowContext(ctx, `SELECT USER FROM DUAL`).Scan(&owner)
	}

	ir := &model.SchemaIR{
		Dialect: model.DialectOracle,
		Name:    owner,
		Tables:  make([]model.TableIR, 0),
	}

	tableMap := make(map[string]*model.TableIR)
	tableOrder := make([]string, 0)

	// 1. 表清单与表注释（过滤回收站 BIN$ 与临时表）
	tRows, err := s.db.QueryContext(ctx, `
SELECT t.TABLE_NAME, NVL(c.COMMENTS, '')
FROM ALL_TABLES t
LEFT JOIN ALL_TAB_COMMENTS c
  ON c.OWNER = t.OWNER AND c.TABLE_NAME = t.TABLE_NAME AND c.TABLE_TYPE = 'TABLE'
WHERE t.OWNER = :1 AND t.TEMPORARY = 'N' AND t.TABLE_NAME NOT LIKE 'BIN$%'
ORDER BY t.TABLE_NAME`, owner)
	if err != nil {
		return nil, fmt.Errorf("查询 Oracle 表清单失败: %w", err)
	}
	defer tRows.Close()

	for tRows.Next() {
		var name, comment string
		if err := tRows.Scan(&name, &comment); err != nil {
			return nil, err
		}
		if !matchOracleTableFilter(name, opts) {
			continue
		}
		tbl := &model.TableIR{Schema: owner, Name: name, Comment: comment}
		tableMap[name] = tbl
		tableOrder = append(tableOrder, name)
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	if len(tableOrder) == 0 {
		return ir, nil
	}

	// 2. 批量拉取列定义与列注释
	cRows, err := s.db.QueryContext(ctx, `
SELECT col.TABLE_NAME, col.COLUMN_NAME, col.DATA_TYPE,
       col.DATA_LENGTH, col.CHAR_LENGTH, col.DATA_PRECISION, col.DATA_SCALE,
       col.NULLABLE, col.DATA_DEFAULT, col.COLUMN_ID,
       NVL(com.COMMENTS, '')
FROM ALL_TAB_COLUMNS col
LEFT JOIN ALL_COL_COMMENTS com
  ON com.OWNER = col.OWNER AND com.TABLE_NAME = col.TABLE_NAME AND com.COLUMN_NAME = col.COLUMN_NAME
WHERE col.OWNER = :1
ORDER BY col.TABLE_NAME, col.COLUMN_ID`, owner)
	if err != nil {
		return nil, fmt.Errorf("查询 Oracle 列定义失败: %w", err)
	}
	defer cRows.Close()

	for cRows.Next() {
		var tblName, colName, dataType, nullable, comment string
		var dataLen, charLen, prec, scale sql.NullInt64
		var colDefault sql.NullString
		var pos int
		if err := cRows.Scan(&tblName, &colName, &dataType, &dataLen, &charLen, &prec, &scale, &nullable, &colDefault, &pos, &comment); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		fullType := formatOracleColumnType(dataType, dataLen, charLen, prec, scale)
		defVal := ""
		if colDefault.Valid {
			defVal = strings.TrimSpace(colDefault.String)
		}
		tbl.Columns = append(tbl.Columns, model.ColumnIR{
			Name:         colName,
			DataType:     dataType,
			ColumnType:   fullType,
			Nullable:     strings.EqualFold(nullable, "Y"),
			DefaultValue: defVal,
			Comment:      comment,
			Position:     pos,
		})
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	// 3. 批量拉取主键与二级索引
	pkIndexNames := make(map[string]bool)
	pkRows, err := s.db.QueryContext(ctx, `
SELECT c.TABLE_NAME, NVL(c.INDEX_NAME, c.CONSTRAINT_NAME), cc.COLUMN_NAME
FROM ALL_CONSTRAINTS c
JOIN ALL_CONS_COLUMNS cc
  ON cc.OWNER = c.OWNER AND cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME AND cc.TABLE_NAME = c.TABLE_NAME
WHERE c.OWNER = :1 AND c.CONSTRAINT_TYPE = 'P'
ORDER BY c.TABLE_NAME, cc.POSITION`, owner)
	if err != nil {
		return nil, fmt.Errorf("查询 Oracle 主键失败: %w", err)
	}
	defer pkRows.Close()

	for pkRows.Next() {
		var tblName, pkIdxName, colName string
		if err := pkRows.Scan(&tblName, &pkIdxName, &colName); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		tbl.PrimaryKey = append(tbl.PrimaryKey, colName)
		pkIndexNames[tblName+"."+pkIdxName] = true
	}
	if err := pkRows.Err(); err != nil {
		return nil, err
	}

	iRows, err := s.db.QueryContext(ctx, `
SELECT i.TABLE_NAME, i.INDEX_NAME, i.UNIQUENESS, i.INDEX_TYPE, ic.COLUMN_NAME
FROM ALL_INDEXES i
JOIN ALL_IND_COLUMNS ic
  ON ic.INDEX_OWNER = i.OWNER AND ic.INDEX_NAME = i.INDEX_NAME
WHERE i.TABLE_OWNER = :1 AND i.INDEX_TYPE NOT LIKE 'LOB%'
ORDER BY i.TABLE_NAME, i.INDEX_NAME, ic.COLUMN_POSITION`, owner)
	if err != nil {
		return nil, fmt.Errorf("查询 Oracle 索引失败: %w", err)
	}
	defer iRows.Close()

	type idxKey struct{ tbl, idx string }
	idxMap := make(map[idxKey]*model.IndexIR)
	for iRows.Next() {
		var tblName, idxName, uniq, idxType, colName string
		if err := iRows.Scan(&tblName, &idxName, &uniq, &idxType, &colName); err != nil {
			return nil, err
		}
		if _, ok := tableMap[tblName]; !ok {
			continue
		}
		if pkIndexNames[tblName+"."+idxName] {
			continue
		}
		k := idxKey{tblName, idxName}
		idx, exists := idxMap[k]
		if !exists {
			idx = &model.IndexIR{
				Name:   idxName,
				Unique: strings.EqualFold(uniq, "UNIQUE"),
				Type:   idxType,
			}
			idxMap[k] = idx
		}
		idx.Columns = append(idx.Columns, colName)
	}
	if err := iRows.Err(); err != nil {
		return nil, err
	}
	for k, idx := range idxMap {
		tableMap[k.tbl].Indexes = append(tableMap[k.tbl].Indexes, *idx)
	}

	// 4. 批量拉取外键约束
	fRows, err := s.db.QueryContext(ctx, `
SELECT c.TABLE_NAME, c.CONSTRAINT_NAME, src_cc.COLUMN_NAME,
       ref_c.OWNER, ref_c.TABLE_NAME, ref_cc.COLUMN_NAME,
       NVL(c.DELETE_RULE, 'NO ACTION')
FROM ALL_CONSTRAINTS c
JOIN ALL_CONS_COLUMNS src_cc
  ON src_cc.OWNER = c.OWNER AND src_cc.CONSTRAINT_NAME = c.CONSTRAINT_NAME
JOIN ALL_CONSTRAINTS ref_c
  ON ref_c.OWNER = c.R_OWNER AND ref_c.CONSTRAINT_NAME = c.R_CONSTRAINT_NAME
JOIN ALL_CONS_COLUMNS ref_cc
  ON ref_cc.OWNER = ref_c.OWNER AND ref_cc.CONSTRAINT_NAME = ref_c.CONSTRAINT_NAME AND ref_cc.POSITION = src_cc.POSITION
WHERE c.OWNER = :1 AND c.CONSTRAINT_TYPE = 'R'
ORDER BY c.TABLE_NAME, c.CONSTRAINT_NAME, src_cc.POSITION`, owner)
	if err != nil {
		return nil, fmt.Errorf("查询 Oracle 外键失败: %w", err)
	}
	defer fRows.Close()

	type fkKey struct{ tbl, name string }
	fkByKey := make(map[fkKey]*model.ForeignKey)
	for fRows.Next() {
		var tblName, fkName, colName, refOwner, refTable, refCol, delRule string
		if err := fRows.Scan(&tblName, &fkName, &colName, &refOwner, &refTable, &refCol, &delRule); err != nil {
			return nil, err
		}
		if _, ok := tableMap[tblName]; !ok {
			continue
		}
		k := fkKey{tblName, fkName}
		fk, exists := fkByKey[k]
		if !exists {
			fk = &model.ForeignKey{
				Name:      fkName,
				RefSchema: refOwner,
				RefTable:  refTable,
				OnDelete:  delRule,
			}
			fkByKey[k] = fk
		}
		fk.Columns = append(fk.Columns, colName)
		fk.RefColumns = append(fk.RefColumns, refCol)
	}
	if err := fRows.Err(); err != nil {
		return nil, err
	}
	for k, fk := range fkByKey {
		tableMap[k.tbl].ForeignKeys = append(tableMap[k.tbl].ForeignKeys, *fk)
	}

	for _, name := range tableOrder {
		tbl := tableMap[name]
		sort.Slice(tbl.Indexes, func(i, j int) bool { return tbl.Indexes[i].Name < tbl.Indexes[j].Name })
		sort.Slice(tbl.ForeignKeys, func(i, j int) bool { return tbl.ForeignKeys[i].Name < tbl.ForeignKeys[j].Name })
		ir.Tables = append(ir.Tables, *tbl)
	}
	return ir, nil
}

// ExecDDL 逐条执行 Oracle DDL（必须剥离末尾分号，否则 Oracle 报 ORA-00911）
func (s *Session) ExecDDL(ctx context.Context, owner, ddl string) error {
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	if owner != "" {
		if _, err := conn.ExecContext(ctx, "ALTER SESSION SET CURRENT_SCHEMA = "+quoteOracle(strings.ToUpper(owner))); err != nil {
			return fmt.Errorf("切换 Oracle 目标 Schema 失败: %w", err)
		}
	}
	for _, stmt := range strings.Split(ddl, ";") {
		clean := strings.TrimSpace(stmt)
		if clean == "" {
			continue
		}
		if _, err := conn.ExecContext(ctx, clean); err != nil {
			return err
		}
	}
	return nil
}

func formatOracleColumnType(dataType string, dataLen, charLen, prec, scale sql.NullInt64) string {
	upper := strings.ToUpper(strings.TrimSpace(dataType))
	switch upper {
	case "VARCHAR2", "NVARCHAR2", "CHAR", "NCHAR":
		n := charLen.Int64
		if !charLen.Valid || n <= 0 {
			n = dataLen.Int64
		}
		if n > 0 {
			return fmt.Sprintf("%s(%d)", upper, n)
		}
		return upper
	case "RAW":
		if dataLen.Valid && dataLen.Int64 > 0 {
			return fmt.Sprintf("RAW(%d)", dataLen.Int64)
		}
		return upper
	case "NUMBER":
		if prec.Valid {
			if scale.Valid && scale.Int64 != 0 {
				return fmt.Sprintf("NUMBER(%d,%d)", prec.Int64, scale.Int64)
			}
			return fmt.Sprintf("NUMBER(%d)", prec.Int64)
		}
		return "NUMBER"
	default:
		return upper
	}
}

func matchOracleTableFilter(name string, opts driver.InspectOpts) bool {
	if len(opts.IncludeTables) > 0 {
		matched := false
		for _, inc := range opts.IncludeTables {
			if strings.EqualFold(inc, name) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, exc := range opts.ExcludeTables {
		if strings.EqualFold(exc, name) {
			return false
		}
	}
	return true
}
