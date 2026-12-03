package schema

import (
	"strings"
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestDiffSchemasDAGOrderAndRiskClassification(t *testing.T) {
	src := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			// 故意把子表 orders 排在父表 users 前面，验证 DAG 拓扑排序能把 users 排在前面
			{
				Name:       "orders",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "bigint", Nullable: false, AutoIncrement: true},
					{Name: "user_id", ColumnType: "bigint", Nullable: false},
				},
				ForeignKeys: []model.ForeignKey{
					{Name: "fk_orders_user", Columns: []string{"user_id"}, RefTable: "users", RefColumns: []string{"id"}, OnDelete: "CASCADE"},
				},
			},
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "bigint", Nullable: false, AutoIncrement: true},
					{Name: "email", ColumnType: "varchar(128)", Nullable: false},
				},
			},
			{
				Name:       "products",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "int", Nullable: false},
					{Name: "title", ColumnType: "varchar(255)", Nullable: false},
					{Name: "sku", ColumnType: "varchar(64)", Nullable: true},
					{Name: "price_cents", ColumnType: "bigint", Nullable: false}, // NOT NULL 且无默认值 -> DANGEROUS
				},
				Indexes: []model.IndexIR{
					{Name: "idx_products_sku", Unique: true, Columns: []string{"sku"}},
				},
			},
		},
	}

	dst := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			{
				Name:       "products",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "int(11)", Nullable: false}, // MySQL 8.0 显示宽度应被归一化为等价
					{Name: "title", ColumnType: "varchar(128)", Nullable: false},
					{Name: "legacy_col", ColumnType: "text", Nullable: true},
				},
			},
			{
				Name:       "old_audit",
				PrimaryKey: []string{"id"},
				Columns:    []model.ColumnIR{{Name: "id", ColumnType: "bigint", Nullable: false}},
			},
		},
	}

	diff := DiffSchemas(src, dst, DiffOptions{})

	// 1. 验证 users 排在 orders 之前
	usersIdx, ordersIdx := -1, -1
	var foundDropTable, foundDropCol, foundNotNullAdd, foundInt11Change bool
	for i, s := range diff.Statements {
		if s.ObjectName == "users" && s.Action == "ADD" {
			usersIdx = i
		}
		if s.ObjectName == "orders" && s.Action == "ADD" {
			ordersIdx = i
		}
		if s.ObjectName == "old_audit" && s.Action == "DROP" {
			foundDropTable = true
			if s.RiskLevel != model.RiskDangerous || s.Checked {
				t.Fatalf("DROP TABLE must be DANGEROUS and unchecked: %+v", s)
			}
		}
		if s.ObjectName == "products.legacy_col" && s.Action == "DROP" {
			foundDropCol = true
			if s.RiskLevel != model.RiskDangerous || s.Checked {
				t.Fatalf("DROP COLUMN must be DANGEROUS and unchecked: %+v", s)
			}
		}
		if s.ObjectName == "products.price_cents" && s.Action == "ADD" {
			foundNotNullAdd = true
			if s.RiskLevel != model.RiskDangerous || s.Checked {
				t.Fatalf("ADD NOT NULL without default must be DANGEROUS and unchecked: %+v", s)
			}
		}
		if s.ObjectName == "products.id" {
			foundInt11Change = true
		}
	}

	if usersIdx < 0 || ordersIdx < 0 || usersIdx >= ordersIdx {
		t.Fatalf("expected users created before orders via DAG sort, got users=%d orders=%d", usersIdx, ordersIdx)
	}
	if !foundDropTable || !foundDropCol || !foundNotNullAdd {
		t.Fatalf("missing expected dangerous statements: dropTable=%v dropCol=%v notNullAdd=%v", foundDropTable, foundDropCol, foundNotNullAdd)
	}
	if foundInt11Change {
		t.Fatal("int(11) and int should be normalized as equivalent on MySQL")
	}
}

func TestDiffSchemasCircularForeignKeySplitting(t *testing.T) {
	src := &model.SchemaIR{
		Dialect: model.DialectPostgres,
		Name:    "public",
		Tables: []model.TableIR{
			{
				Name:       "alpha",
				PrimaryKey: []string{"id"},
				Columns:    []model.ColumnIR{{Name: "id", ColumnType: "bigint", Nullable: false}, {Name: "beta_id", ColumnType: "bigint", Nullable: true}},
				ForeignKeys: []model.ForeignKey{
					{Name: "fk_alpha_beta", Columns: []string{"beta_id"}, RefTable: "beta", RefColumns: []string{"id"}},
				},
			},
			{
				Name:       "beta",
				PrimaryKey: []string{"id"},
				Columns:    []model.ColumnIR{{Name: "id", ColumnType: "bigint", Nullable: false}, {Name: "alpha_id", ColumnType: "bigint", Nullable: true}},
				ForeignKeys: []model.ForeignKey{
					{Name: "fk_beta_alpha", Columns: []string{"alpha_id"}, RefTable: "alpha", RefColumns: []string{"id"}},
				},
			},
		},
	}
	dst := &model.SchemaIR{Dialect: model.DialectPostgres, Name: "public"}

	diff := DiffSchemas(src, dst, DiffOptions{})
	// 应生成 2 条无外键的 CREATE TABLE + 2 条后补 ALTER TABLE ADD CONSTRAINT
	if len(diff.Statements) != 4 {
		t.Fatalf("expected 4 statements for circular FK cycle, got %d: %+v", len(diff.Statements), diff.Statements)
	}
	if strings.Contains(diff.Statements[0].SQL, "FOREIGN KEY") || strings.Contains(diff.Statements[1].SQL, "FOREIGN KEY") {
		t.Fatalf("CREATE TABLE for cyclic tables should defer foreign keys: %+v", diff.Statements[:2])
	}
	if !strings.Contains(diff.Statements[2].SQL, "ADD CONSTRAINT") || !strings.Contains(diff.Statements[3].SQL, "ADD CONSTRAINT") {
		t.Fatalf("expected deferred ADD CONSTRAINT statements: %+v", diff.Statements[2:])
	}
}

func TestDiffSchemasOracleDialectGuards(t *testing.T) {
	src := &model.SchemaIR{
		Dialect: model.DialectOracle,
		Name:    "APP",
		Tables: []model.TableIR{{
			Name:       "ORDERS",
			PrimaryKey: []string{"ID"},
			Columns: []model.ColumnIR{
				{Name: "ID", ColumnType: "NUMBER(19)", Nullable: false},
				{Name: "TITLE", ColumnType: "VARCHAR2(256)", Nullable: false, Comment: "订单标题"},
				{Name: "REMARK", ColumnType: "VARCHAR2(500)", Nullable: true, Comment: "备注"},
			},
		}},
	}
	dst := &model.SchemaIR{
		Dialect: model.DialectOracle,
		Name:    "APP",
		Tables: []model.TableIR{{
			Name:       "ORDERS",
			PrimaryKey: []string{"ID"},
			Columns: []model.ColumnIR{
				{Name: "ID", ColumnType: "NUMBER(19)", Nullable: false},
				// 同为 NOT NULL，长度扩大 128 -> 256：Oracle MODIFY 不得重复输出 NOT NULL（防 ORA-01442）
				{Name: "TITLE", ColumnType: "VARCHAR2(128)", Nullable: false},
			},
		}},
	}

	diff := DiffSchemas(src, dst, DiffOptions{})
	if len(diff.Statements) != 2 {
		t.Fatalf("expected 2 statements (ADD REMARK + MODIFY TITLE), got %d: %+v", len(diff.Statements), diff.Statements)
	}

	addStmt := diff.Statements[0]
	if strings.Contains(addStmt.SQL, "ADD COLUMN") || !strings.Contains(addStmt.SQL, `ALTER TABLE "ORDERS" ADD ("REMARK"`) {
		t.Fatalf("Oracle ADD column syntax invalid: %s", addStmt.SQL)
	}

	modStmt := diff.Statements[1]
	if strings.Contains(modStmt.SQL, "NOT NULL") {
		t.Fatalf("Oracle MODIFY must omit redundant NOT NULL to prevent ORA-01442: %s", modStmt.SQL)
	}
	if !strings.Contains(modStmt.SQL, `COMMENT ON COLUMN "ORDERS"."TITLE"`) {
		t.Fatalf("expected Oracle COMMENT ON COLUMN statement: %s", modStmt.SQL)
	}
}

func TestDiffSchemasTableAndColumnVisualDetails(t *testing.T) {
	src := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			{
				Name:       "same_tbl",
				PrimaryKey: []string{"id"},
				Columns:    []model.ColumnIR{{Name: "id", ColumnType: "bigint", Nullable: false}},
			},
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "bigint", Nullable: false, AutoIncrement: true},
					{Name: "nickname", ColumnType: "varchar(128)", Nullable: false, DefaultValue: "''", Comment: "用户昵称"},
					{Name: "vip_level", ColumnType: "tinyint", Nullable: true, DefaultValue: "0"},
				},
			},
		},
	}
	dst := &model.SchemaIR{
		Dialect: model.DialectMySQL,
		Name:    "app",
		Tables: []model.TableIR{
			{
				Name:       "same_tbl",
				PrimaryKey: []string{"id"},
				Columns:    []model.ColumnIR{{Name: "id", ColumnType: "bigint", Nullable: false}},
			},
			{
				Name:       "users",
				PrimaryKey: []string{"id"},
				Columns: []model.ColumnIR{
					{Name: "id", ColumnType: "bigint", Nullable: false, AutoIncrement: true},
					{Name: "nickname", ColumnType: "varchar(64)", Nullable: true, Comment: "旧注释"},
					{Name: "legacy_bio", ColumnType: "text", Nullable: true},
				},
			},
		},
	}

	diff := DiffSchemas(src, dst, DiffOptions{})
	if len(diff.Tables) != 2 {
		t.Fatalf("expected 2 TableDiffs (MODIFY users + SAME same_tbl), got %d", len(diff.Tables))
	}
	// MODIFY 表必须排在 SAME 表前面
	if diff.Tables[0].TableName != "users" || diff.Tables[0].Status != "MODIFY" {
		t.Fatalf("expected first table to be MODIFY users, got %+v", diff.Tables[0])
	}
	if diff.Tables[1].TableName != "same_tbl" || diff.Tables[1].Status != "SAME" {
		t.Fatalf("expected second table to be SAME same_tbl, got %+v", diff.Tables[1])
	}

	users := diff.Tables[0]
	if users.SourceDDL == "" || users.TargetDDL == "" {
		t.Fatal("expected both SourceDDL and TargetDDL rendered for comparison")
	}
	if len(users.ColumnDiffs) != 4 {
		t.Fatalf("expected 4 column diffs (id SAME, nickname MODIFY, vip_level ADD, legacy_bio DROP), got %d", len(users.ColumnDiffs))
	}
	nick := users.ColumnDiffs[1]
	if nick.ColumnName != "nickname" || nick.Status != "MODIFY" || nick.StatementID == "" {
		t.Fatalf("unexpected nickname diff: %+v", nick)
	}
	joinedChanged := strings.Join(nick.ChangedFields, ",")
	for _, want := range []string{"type", "nullable", "default", "comment"} {
		if !strings.Contains(joinedChanged, want) {
			t.Fatalf("expected changed_fields to contain %q, got %v", want, nick.ChangedFields)
		}
	}
}
