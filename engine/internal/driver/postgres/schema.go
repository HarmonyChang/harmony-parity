package postgres

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func (s *Session) ListSchemas(ctx context.Context) ([]string, error) {
	rows, err := s.pool.Query(ctx, `
SELECT nspname
FROM pg_catalog.pg_namespace
WHERE nspname NOT LIKE 'pg_%' AND nspname <> 'information_schema'
ORDER BY nspname`)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL Schema 列表失败: %w", err)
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

// InspectSchema 直接批量查询 pg_catalog（绕过信息不全的 information_schema，且杜绝 N+1）
func (s *Session) InspectSchema(ctx context.Context, schemaName string, opts driver.InspectOpts) (*model.SchemaIR, error) {
	if schemaName == "" {
		schemaName = "public"
	}
	ir := &model.SchemaIR{
		Dialect: model.DialectPostgres,
		Name:    schemaName,
		Tables:  make([]model.TableIR, 0),
	}

	tableMap := make(map[string]*model.TableIR)
	tableOrder := make([]string, 0)

	// 1. 表清单与注释
	tRows, err := s.pool.Query(ctx, `
SELECT c.relname, COALESCE(obj_description(c.oid, 'pg_class'), '')
FROM pg_catalog.pg_class c
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = $1 AND c.relkind IN ('r', 'p')
ORDER BY c.relname`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL 表清单失败: %w", err)
	}
	defer tRows.Close()

	for tRows.Next() {
		var name, comment string
		if err := tRows.Scan(&name, &comment); err != nil {
			return nil, err
		}
		if !matchPGTableFilter(name, opts) {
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
	cRows, err := s.pool.Query(ctx, `
SELECT c.relname, a.attname,
       pg_catalog.format_type(a.atttypid, a.atttypmod) AS full_type,
       NOT a.attnotnull AS is_nullable,
       COALESCE(pg_catalog.pg_get_expr(ad.adbin, ad.adrelid), '') AS col_default,
       a.attidentity::text,
       a.attgenerated::text,
       COALESCE(col_description(c.oid, a.attnum), '') AS col_comment,
       COALESCE(co.collname, '') AS col_collation,
       a.attnum
FROM pg_catalog.pg_attribute a
JOIN pg_catalog.pg_class c ON c.oid = a.attrelid
JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
LEFT JOIN pg_catalog.pg_attrdef ad ON ad.adrelid = a.attrelid AND ad.adnum = a.attnum
LEFT JOIN pg_catalog.pg_collation co ON co.oid = a.attcollation AND a.attcollation <> 0
WHERE n.nspname = $1 AND c.relkind IN ('r', 'p') AND a.attnum > 0 AND NOT a.attisdropped
ORDER BY c.relname, a.attnum`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL 列定义失败: %w", err)
	}
	defer cRows.Close()

	for cRows.Next() {
		var tblName, colName, fullType, colDefault, identity, generated, comment, collation string
		var nullable bool
		var pos int
		if err := cRows.Scan(&tblName, &colName, &fullType, &nullable, &colDefault, &identity, &generated, &comment, &collation, &pos); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		autoInc := identity != "" || strings.HasPrefix(strings.ToLower(colDefault), "nextval(")
		tbl.Columns = append(tbl.Columns, model.ColumnIR{
			Name:          colName,
			DataType:      fullType,
			ColumnType:    fullType,
			Nullable:      nullable,
			DefaultValue:  colDefault,
			AutoIncrement: autoInc,
			Generated:     generated != "",
			Comment:       comment,
			Collation:     collation,
			Position:      pos,
		})
	}
	if err := cRows.Err(); err != nil {
		return nil, err
	}

	// 3. 批量拉取主键与二级索引
	iRows, err := s.pool.Query(ctx, `
SELECT t.relname, ic.relname, i.indisprimary, i.indisunique, am.amname,
       a.attname
FROM pg_catalog.pg_index i
JOIN pg_catalog.pg_class t ON t.oid = i.indrelid
JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
JOIN pg_catalog.pg_class ic ON ic.oid = i.indexrelid
JOIN pg_catalog.pg_am am ON am.oid = ic.relam
JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord) ON true
JOIN pg_catalog.pg_attribute a ON a.attrelid = t.oid AND a.attnum = k.attnum
WHERE n.nspname = $1 AND t.relkind IN ('r', 'p')
ORDER BY t.relname, ic.relname, k.ord`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL 索引失败: %w", err)
	}
	defer iRows.Close()

	type idxKey struct{ tbl, idx string }
	idxMap := make(map[idxKey]*model.IndexIR)
	for iRows.Next() {
		var tblName, idxName, amName, colName string
		var isPrimary, isUnique bool
		if err := iRows.Scan(&tblName, &idxName, &isPrimary, &isUnique, &amName, &colName); err != nil {
			return nil, err
		}
		tbl, ok := tableMap[tblName]
		if !ok {
			continue
		}
		if isPrimary {
			tbl.PrimaryKey = append(tbl.PrimaryKey, colName)
			continue
		}
		k := idxKey{tblName, idxName}
		idx, exists := idxMap[k]
		if !exists {
			idx = &model.IndexIR{Name: idxName, Unique: isUnique, Type: amName}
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
	fRows, err := s.pool.Query(ctx, `
SELECT src_t.relname, con.conname, src_a.attname,
       ref_n.nspname, ref_t.relname, ref_a.attname,
       con.confdeltype::text, con.confupdtype::text
FROM pg_catalog.pg_constraint con
JOIN pg_catalog.pg_class src_t ON src_t.oid = con.conrelid
JOIN pg_catalog.pg_namespace src_n ON src_n.oid = src_t.relnamespace
JOIN pg_catalog.pg_class ref_t ON ref_t.oid = con.confrelid
JOIN pg_catalog.pg_namespace ref_n ON ref_n.oid = ref_t.relnamespace
JOIN LATERAL unnest(con.conkey, con.confkey) WITH ORDINALITY AS cols(src_attnum, ref_attnum, ord) ON true
JOIN pg_catalog.pg_attribute src_a ON src_a.attrelid = src_t.oid AND src_a.attnum = cols.src_attnum
JOIN pg_catalog.pg_attribute ref_a ON ref_a.attrelid = ref_t.oid AND ref_a.attnum = cols.ref_attnum
WHERE src_n.nspname = $1 AND con.contype = 'f'
ORDER BY src_t.relname, con.conname, cols.ord`, schemaName)
	if err != nil {
		return nil, fmt.Errorf("查询 PostgreSQL 外键失败: %w", err)
	}
	defer fRows.Close()

	type fkKey struct{ tbl, name string }
	fkByKey := make(map[fkKey]*model.ForeignKey)
	for fRows.Next() {
		var tblName, fkName, colName, refSchema, refTable, refCol, delCode, updCode string
		if err := fRows.Scan(&tblName, &fkName, &colName, &refSchema, &refTable, &refCol, &delCode, &updCode); err != nil {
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
				OnDelete:  pgFKAction(delCode),
				OnUpdate:  pgFKAction(updCode),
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
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if schemaName != "" {
		quoted := `"` + strings.ReplaceAll(schemaName, `"`, `""`) + `"`
		if _, err := conn.Exec(ctx, "SET search_path TO "+quoted); err != nil {
			return fmt.Errorf("设置 PostgreSQL search_path 失败: %w", err)
		}
	}
	for _, stmt := range strings.Split(ddl, ";") {
		if clean := strings.TrimSpace(stmt); clean != "" {
			if _, err := conn.Exec(ctx, clean); err != nil {
				return err
			}
		}
	}
	return nil
}

func pgFKAction(code string) string {
	switch code {
	case "c":
		return "CASCADE"
	case "n":
		return "SET NULL"
	case "d":
		return "SET DEFAULT"
	case "r":
		return "RESTRICT"
	default:
		return "NO ACTION"
	}
}

func matchPGTableFilter(name string, opts driver.InspectOpts) bool {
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
