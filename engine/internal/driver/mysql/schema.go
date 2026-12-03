package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Session) ListSchemas(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT SCHEMA_NAME
FROM INFORMATION_SCHEMA.SCHEMATA
WHERE SCHEMA_NAME NOT IN ('information_schema', 'mysql', 'performance_schema', 'sys')
ORDER BY SCHEMA_NAME`)
	if err != nil {
		return nil, fmt.Errorf("查询 MySQL Schema 列表失败: %w", err)
	}
	defer rows.Close()

	out := make([]string, 0)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// InspectSchema 使用 4 条批量系统字典查询一次性拉取整个 Schema 元数据，杜绝 N+1 查询
func (s *Session) InspectSchema(ctx context.Context, schemaName string, opts driver.InspectOpts) (*model.SchemaIR, error) {
	ir := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    schemaName,
		Tables:  make([]model.TableIR, 0),
	}

	tableMap := make(map[string]*model.TableIR)
	tableOrder := make([]string, 0)

	// 1. 表清单与表注释
	tRows, err := s.db.QueryContext(ctx, `
SELECT TABLE_NAME, COALESCE(TABLE_COMMENT, '')
FROM INFORMATION_SCHEMA.TABLES
WHERE TABLE_SCHEMA = ? AND TABLE_TYPE = 'BASE TABLE'
ORDER BY TABLE_NAME`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 MySQL 表清单失败: %w", err)
	}
	defer tRows.Close()

	for tRows.Next() {
		var name, comment string
		if err := tRows.Scan(&name, &comment); err != nil {
			return nil, err
		}
		if !matchTableFilter(name, opts) {
			continue
		}
		tbl := &model.TableIR{Schema: schemaName, Name: name, Comment: comment}
		tableMap[name] = tbl
		tableOrder = append(tableOrder, name)
	}
	if err := tRows.Err(); err != nil {
		return nil, err
	}
	if len(tableOrder) == 0 {
		return ir, nil
	}

	// 2. 批量拉取列定义
	cRows, err := s.db.QueryContext(ctx, `
SELECT TABLE_NAME, COLUMN_NAME, DATA_TYPE, COLUMN_TYPE, IS_NULLABLE,
       COLUMN_DEFAULT, COALESCE(EXTRA, ''), COALESCE(COLUMN_COMMENT, ''),
       COALESCE(COLLATION_NAME, ''), ORDINAL_POSITION
FROM INFORMATION_SCHEMA.COLUMNS
WHERE TABLE_SCHEMA = ?
ORDER BY TABLE_NAME, ORDINAL_POSITION`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 MySQL 列定义失败: %w", err)
	}
	defer cRows.Close()

	for cRows.Next() {
		var tblName, colName, dataType, colType, isNullable, extra, comment, collation string
		var colDefault sql.NullString
		var pos int
		if err := cRows.Scan(&tblName, &colName, &dataType, &colType, &isNullable, &colDefault, &extra, &comment, &collation, &pos); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		extraLower := strings.ToLower(extra)
		defVal := ""
		if colDefault.Valid {
			defVal = formatMySQLDefault(dataType, colDefault.String)
		}
		tbl.Columns = append(tbl.Columns, model.ColumnIR{
			Name:          colName,
			DataType:      dataType,
			ColumnType:    colType,
			Nullable:      strings.EqualFold(isNullable, "YES"),
			DefaultValue:  defVal,
			AutoIncrement: strings.Contains(extraLower, "auto_increment"),
			Generated:     strings.Contains(extraLower, "generated"),
			Comment:       comment,
			Collation:     collation,
			Position:      pos,
		})
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	// 3. 批量拉取主键与二级索引
	iRows, err := s.db.QueryContext(ctx, `
SELECT TABLE_NAME, INDEX_NAME, NON_UNIQUE, COLUMN_NAME, COALESCE(INDEX_TYPE, '')
FROM INFORMATION_SCHEMA.STATISTICS
WHERE TABLE_SCHEMA = ?
ORDER BY TABLE_NAME, INDEX_NAME, SEQ_IN_INDEX`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 MySQL 索引失败: %w", err)
	}
	defer iRows.Close()

	type idxKey struct{ tbl, idx string }
	idxMap := make(map[idxKey]*model.IndexIR)
	for iRows.Next() {
		var tblName, idxName, colName, idxType string
		var nonUnique int
		if err := iRows.Scan(&tblName, &idxName, &nonUnique, &colName, &idxType); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		if idxName == "PRIMARY" {
			tbl.PrimaryKey = append(tbl.PrimaryKey, colName)
			continue
		}
		k := idxKey{tblName, idxName}
		idx, exists := idxMap[k]
		if !exists {
			idx = &model.IndexIR{Name: idxName, Unique: nonUnique == 0, Type: idxType}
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
SELECT k.TABLE_NAME, k.CONSTRAINT_NAME, k.COLUMN_NAME,
       k.REFERENCED_TABLE_SCHEMA, k.REFERENCED_TABLE_NAME, k.REFERENCED_COLUMN_NAME,
       COALESCE(r.DELETE_RULE, 'NO ACTION'), COALESCE(r.UPDATE_RULE, 'NO ACTION')
FROM INFORMATION_SCHEMA.KEY_COLUMN_USAGE k
JOIN INFORMATION_SCHEMA.REFERENTIAL_CONSTRAINTS r
  ON k.CONSTRAINT_SCHEMA = r.CONSTRAINT_SCHEMA AND k.CONSTRAINT_NAME = r.CONSTRAINT_NAME AND k.TABLE_NAME = r.TABLE_NAME
WHERE k.TABLE_SCHEMA = ? AND k.REFERENCED_TABLE_NAME IS NOT NULL
ORDER BY k.TABLE_NAME, k.CONSTRAINT_NAME, k.ORDINAL_POSITION`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 MySQL 外键失败: %w", err)
	}
	defer fRows.Close()

	type fkKey struct{ tbl, name string }
	fkByKey := make(map[fkKey]*model.ForeignKey)
	for fRows.Next() {
		var tblName, fkName, colName, refSchema, refTable, refCol, delRule, updRule string
		if err := fRows.Scan(&tblName, &fkName, &colName, &refSchema, &refTable, &refCol, &delRule, &updRule); err != nil {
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
				RefSchema: refSchema,
				RefTable:  refTable,
				OnDelete:  delRule,
				OnUpdate:  updRule,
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

func (s *Session) ExecDDL(ctx context.Context, schemaName, ddl string) error {
	if schemaName != "" {
		if _, err := s.db.ExecContext(ctx, "USE `"+strings.ReplaceAll(schemaName, "`", "``")+"`"); err != nil {
			return fmt.Errorf("切换 MySQL 目标库失败: %w", err)
		}
	}
	for _, stmt := range splitSQLStatements(ddl) {
		if _, err := s.db.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

func formatMySQLDefault(dataType, raw string) string {
	upper := strings.ToUpper(strings.TrimSpace(raw))
	if upper == "CURRENT_TIMESTAMP" || strings.HasPrefix(upper, "CURRENT_TIMESTAMP(") {
		return raw
	}
	switch strings.ToLower(dataType) {
	case "tinyint", "smallint", "mediumint", "int", "integer", "bigint", "decimal", "numeric", "float", "double", "bit":
		return raw
	default:
		if strings.HasPrefix(raw, "'") && strings.HasSuffix(raw, "'") {
			return raw
		}
		return "'" + strings.ReplaceAll(raw, "'", "''") + "'"
	}
}

func matchTableFilter(name string, opts driver.InspectOpts) bool {
	if len(opts.IncludeTables) > 0 {
		matched := false
		for _, inc := range opts.IncludeTables {
			if inc == name {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	for _, exc := range opts.ExcludeTables {
		if exc == name {
			return false
		}
	}
	return true
}

func splitSQLStatements(sqlText string) []string {
	parts := strings.Split(sqlText, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := strings.TrimSpace(p); s != "" {
			out = append(out, s)
		}
	}
	return out
}
