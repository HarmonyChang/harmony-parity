package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/api"
	"github.com/HarmonyChang/harmony-parity/engine/internal/config"
	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	redisdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/redis"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/schema"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
	"github.com/HarmonyChang/harmony-parity/engine/internal/syncer"
	"github.com/HarmonyChang/harmony-parity/engine/internal/tunnel"
)

func runProfileCmd(args []string) {
	if len(args) < 1 || args[0] != "validate" {
		fmt.Println("用法: harmony-parity profile validate -f <job.yaml>")
		os.Exit(2)
	}
	fs := flag.NewFlagSet("profile validate", flag.ExitOnError)
	filePath := fs.String("f", "", "YAML 任务模板路径")
	_ = fs.Parse(args[1:])
	if strings.TrimSpace(*filePath) == "" {
		log.Fatal("请通过 -f 指定 YAML 模板文件路径")
	}
	raw, err := os.ReadFile(*filePath)
	if err != nil {
		log.Fatalf("读取模板文件失败: %v", err)
	}
	prof, err := config.ParseProfileYAML(raw)
	if err != nil {
		log.Fatalf("模板校验失败: %v", err)
	}
	fmt.Printf("模板校验通过: %s (kind=%s, source=%s, target=%s, mask_rules=%d)\n",
		prof.Name, prof.Kind, prof.Source.Connection, prof.Target.Connection, len(prof.MaskRules))
}

func runDiffCLI(args []string) {
	fs := flag.NewFlagSet("diff", flag.ExitOnError)
	filePath := fs.String("f", "", "YAML 任务模板路径（必填）")
	dataDir := fs.String("data-dir", defaultDataDir(), "SQLite 状态库数据目录")
	apply := fs.Bool("apply", false, "执行生成的 DDL（默认仅 Dry-Run 预览）")
	allowWarn := fs.Bool("allow-warn", false, "与 --apply 联用：允许自动执行 WARN 级语句")
	allowDangerous := fs.Bool("allow-dangerous", false, "与 --apply 联用：允许执行 DANGEROUS 级语句（慎用）")
	confirmTarget := fs.String("confirm-target", "", "当目标为生产库时必须输入完全一致的目标连接名称")
	exitCodeOnDiff := fs.Bool("exit-code-on-diff", false, "仅预览模式：存在结构差异时返回退出码 3（适配 CI 检查）")
	_ = fs.Parse(args)

	prof := mustLoadProfile(*filePath)
	st, sec, reg, cleanupStore := mustOpenCLIEnv(*dataDir)
	defer cleanupStore()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	srcConn, dstConn := mustLoadPair(ctx, st, prof)
	if srcConn.Dialect != dstConn.Dialect {
		log.Fatalf("源库 (%s) 与目标库 (%s) 数据库类型不一致", srcConn.Dialect, dstConn.Dialect)
	}

	srcSchema := resolveSchemaName(prof.Source.Schema, srcConn)
	dstSchema := resolveSchemaName(prof.Target.Schema, dstConn)

	srcSess, srcClose, err := openCLISession(ctx, reg, sec, srcConn, "SRC")
	if err != nil {
		log.Fatalf("连接源库失败: %v", err)
	}
	defer srcClose()

	dstSess, dstClose, err := openCLISession(ctx, reg, sec, dstConn, "DST")
	if err != nil {
		log.Fatalf("连接目标库失败: %v", err)
	}
	defer dstClose()

	type cliSchemaSession interface {
		InspectSchema(ctx context.Context, schemaName string, opts driver.InspectOpts) (*model.SchemaIR, error)
		ExecDDL(ctx context.Context, schemaName, ddl string) error
	}
	sInsp, ok1 := srcSess.(cliSchemaSession)
	dInsp, ok2 := dstSess.(cliSchemaSession)
	if !ok1 || !ok2 {
		log.Fatalf("数据库类型 %s 不支持关系型结构对比", srcConn.Dialect)
	}

	srcIR, err := sInsp.InspectSchema(ctx, srcSchema, driver.InspectOpts{IncludeTables: prof.Tables})
	if err != nil {
		log.Fatalf("读取源库元数据失败: %v", err)
	}
	dstIR, err := dInsp.InspectSchema(ctx, dstSchema, driver.InspectOpts{IncludeTables: prof.Tables})
	if err != nil {
		log.Fatalf("读取目标库元数据失败: %v", err)
	}

	opts := schema.DiffOptions{IgnoreAutoIncrement: true, IgnoreCollation: true}
	if prof.SchemaDiff != nil {
		opts.IgnoreAutoIncrement = prof.SchemaDiff.IgnoreAutoIncrement
		opts.IgnoreComments = prof.SchemaDiff.IgnoreComments
		opts.IgnoreCollation = prof.SchemaDiff.IgnoreCollation
	}
	diff := schema.DiffSchemas(srcIR, dstIR, opts)

	fmt.Printf("结构对比完成 [%s]: %s.%s (%d 表) -> %s.%s (%d 表)，共 %d 条差异 DDL\n",
		diff.Dialect, srcConn.Name, srcSchema, len(srcIR.Tables), dstConn.Name, dstSchema, len(dstIR.Tables), len(diff.Statements))
	for i, stmt := range diff.Statements {
		fmt.Printf("[%02d] [%s] %s (%s)\n%s\n\n", i+1, stmt.RiskLevel, stmt.ObjectName, stmt.Reason, stmt.SQL)
	}

	if len(diff.Statements) == 0 {
		return
	}
	if !*apply {
		if *exitCodeOnDiff {
			os.Exit(3)
		}
		return
	}

	if err := api.ValidateWriteTarget(dstConn, *confirmTarget); err != nil {
		log.Fatalf("安全护栏拦截: %v", err)
	}

	applied := 0
	for _, stmt := range diff.Statements {
		switch stmt.RiskLevel {
		case model.RiskWarn:
			if !*allowWarn {
				fmt.Printf("跳过 WARN 语句（可加 --allow-warn 执行）: %s\n", stmt.ObjectName)
				continue
			}
		case model.RiskDangerous:
			if !*allowDangerous {
				fmt.Printf("跳过 DANGEROUS 语句（可加 --allow-dangerous 执行）: %s\n", stmt.ObjectName)
				continue
			}
		}
		if err := dInsp.ExecDDL(ctx, dstSchema, stmt.SQL); err != nil {
			_ = st.AppendAuditLog(context.Background(), &model.AuditLog{
				ID:                 uuid.NewString(),
				Phase:              "cli.schema_diff.apply",
				RiskLevel:          stmt.RiskLevel,
				StatementOrSummary: fmt.Sprintf("[%s.%s] FAILED: %s (%v)", dstConn.Name, dstSchema, stmt.SQL, err),
				Status:             "FAILED",
				ExecutedAt:         time.Now().UTC(),
			})
			log.Fatalf("执行 DDL 失败（遇错即停）: %v\nSQL: %s", err, stmt.SQL)
		}
		applied++
		_ = st.AppendAuditLog(context.Background(), &model.AuditLog{
			ID:                 uuid.NewString(),
			Phase:              "cli.schema_diff.apply",
			RiskLevel:          stmt.RiskLevel,
			StatementOrSummary: fmt.Sprintf("[%s.%s] %s", dstConn.Name, dstSchema, stmt.SQL),
			Status:             "SUCCESS",
			ExecutedAt:         time.Now().UTC(),
		})
	}
	fmt.Printf("CLI 结构变更完成：成功执行 %d 条 DDL\n", applied)
}

func runSyncOrCloneCLI(args []string, forceClone bool) {
	cmdName := "sync"
	if forceClone {
		cmdName = "clone"
	}
	fs := flag.NewFlagSet(cmdName, flag.ExitOnError)
	filePath := fs.String("f", "", "YAML 任务模板路径")
	resumeJobID := fs.String("resume", "", "按任务 ID 从 SQLite 断点恢复同步")
	retryFailed := fs.Bool("retry-failed", false, "与 --resume 联用：重置并仅重跑失败分片")
	dataDir := fs.String("data-dir", defaultDataDir(), "SQLite 状态库数据目录")
	confirmTarget := fs.String("confirm-target", "", "当目标为生产库时必须输入完全一致的目标连接名称")
	workersOverride := fs.Int("workers", 0, "覆盖并发协程数")
	rateOverride := fs.Int64("max-rows-per-sec", -1, "覆盖限速阈值（行/秒）")
	_ = fs.Parse(args)

	st, sec, reg, cleanupStore := mustOpenCLIEnv(*dataDir)
	defer cleanupStore()

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// 断点续跑分支
	if strings.TrimSpace(*resumeJobID) != "" {
		mgr := syncer.NewManager(st, makeCLISyncOpener(reg, sec, "", ""))
		job, err := mgr.ResumeJob(ctx, strings.TrimSpace(*resumeJobID), *retryFailed, st.GetConnection)
		if err != nil {
			log.Fatalf("恢复断点任务失败: %v", err)
		}
		waitAndPrintCLIJob(ctx, mgr, job.ID)
		return
	}

	prof := mustLoadProfile(*filePath)
	srcConn, dstConn := mustLoadPair(ctx, st, prof)
	if srcConn.Dialect != dstConn.Dialect {
		log.Fatalf("仅支持同构数据库同步：源库 (%s) 与目标库 (%s) 不一致", srcConn.Dialect, dstConn.Dialect)
	}
	if err := api.ValidateWriteTarget(dstConn, *confirmTarget); err != nil {
		log.Fatalf("安全护栏拦截: %v", err)
	}

	// Redis 专项迁移分支
	if srcConn.Dialect == model.DialectRedis || prof.Kind == "redis_sync" {
		runRedisSyncCLI(ctx, st, reg, sec, srcConn, dstConn, prof)
		return
	}

	mode := "diff_sync"
	checksumMode := "db_side"
	allowDelete := false
	workers := 4
	chunkSize := int64(30000)
	maxRows := int64(0)
	batchSize := 1000
	if prof.DataSync != nil {
		mode = prof.DataSync.Mode
		checksumMode = prof.DataSync.ChecksumMode
		allowDelete = prof.DataSync.AllowDelete
		workers = prof.DataSync.Workers
		chunkSize = prof.DataSync.ChunkSize
		maxRows = prof.DataSync.MaxRowsPerSec
		batchSize = prof.DataSync.BatchSize
	}
	if forceClone || prof.Kind == "clone" {
		mode = "fast_clone"
	}
	if *workersOverride > 0 {
		workers = *workersOverride
	}
	if *rateOverride >= 0 {
		maxRows = *rateOverride
	}

	srcSchema := resolveSchemaName(prof.Source.Schema, srcConn)
	dstSchema := resolveSchemaName(prof.Target.Schema, dstConn)

	mgr := syncer.NewManager(st, makeCLISyncOpener(reg, sec, srcConn.ID, dstConn.ID))
	job, err := mgr.StartJob(syncer.JobRequest{
		SrcConn:       srcConn,
		DstConn:       dstConn,
		SrcSchema:     srcSchema,
		DstSchema:     dstSchema,
		Tables:        prof.Tables,
		Mode:          mode,
		ChecksumMode:  checksumMode,
		AllowDelete:   allowDelete,
		Workers:       workers,
		ChunkSize:     chunkSize,
		MaxRowsPerSec: maxRows,
		BatchSize:     batchSize,
		MaskRules:     prof.MaskRules,
	})
	if err != nil {
		log.Fatalf("启动同步任务失败: %v", err)
	}

	fmt.Printf("任务已启动: job_id=%s mode=%s (%s.%s -> %s.%s, mask_rules=%d)\n",
		job.ID, mode, srcConn.Name, srcSchema, dstConn.Name, dstSchema, len(prof.MaskRules))
	waitAndPrintCLIJob(ctx, mgr, job.ID)
}

func runRedisSyncCLI(ctx context.Context, st *store.Store, reg *driver.Registry, sec secret.Store, srcConn, dstConn *model.Connection, prof *config.JobProfile) {
	srcSessRaw, srcClose, err := openCLISession(ctx, reg, sec, srcConn, "SRC")
	if err != nil {
		log.Fatalf("连接源 Redis 失败: %v", err)
	}
	defer srcClose()
	dstSessRaw, dstClose, err := openCLISession(ctx, reg, sec, dstConn, "DST")
	if err != nil {
		log.Fatalf("连接目标 Redis 失败: %v", err)
	}
	defer dstClose()

	srcRS, ok1 := srcSessRaw.(*redisdrv.Session)
	dstRS, ok2 := dstSessRaw.(*redisdrv.Session)
	if !ok1 || !ok2 {
		log.Fatal("Redis 驱动会话类型异常")
	}

	opts := redisdrv.SyncOptions{
		Pattern:              "*",
		ScanCount:            500,
		BigKeyThresholdBytes: 10 * 1024 * 1024,
		PreserveTTL:          true,
		SkipExpiringUnderMS:  5000,
		ReplaceExisting:      true,
	}
	if prof.RedisSync != nil {
		if prof.RedisSync.Pattern != "" {
			opts.Pattern = prof.RedisSync.Pattern
		}
		if prof.RedisSync.ScanCount > 0 {
			opts.ScanCount = prof.RedisSync.ScanCount
		}
		if prof.RedisSync.BigKeyThresholdMB > 0 {
			opts.BigKeyThresholdBytes = prof.RedisSync.BigKeyThresholdMB * 1024 * 1024
		}
		if prof.RedisSync.PreserveTTL != nil {
			opts.PreserveTTL = *prof.RedisSync.PreserveTTL
		}
		opts.SkipExpiringUnderMS = prof.RedisSync.SkipExpiringUnderMS
		if prof.RedisSync.ReplaceExisting != nil {
			opts.ReplaceExisting = *prof.RedisSync.ReplaceExisting
		}
	}

	res, err := srcRS.ExecuteSync(ctx, dstRS, opts)
	if err != nil {
		log.Fatalf("Redis 同步失败: %v", err)
	}
	_ = st.AppendAuditLog(context.Background(), &model.AuditLog{
		ID:                 uuid.NewString(),
		Phase:              "cli.redis_sync.execute",
		RiskLevel:          model.RiskSafe,
		StatementOrSummary: fmt.Sprintf("CLI Redis 迁移 %s -> %s: synced=%d big_split=%d failed=%d", srcConn.Name, dstConn.Name, res.SyncedKeys, res.BigKeysSplit, res.FailedKeys),
		AffectedRows:       res.SyncedKeys,
		Status:             "SUCCESS",
		ExecutedAt:         time.Now().UTC(),
	})
	fmt.Printf("Redis 同步完成：扫描 %d 键，成功迁移 %d 键（大键拆分 %d），跳过已存在 %d，失败 %d，耗时 %d ms\n",
		res.ScannedKeys, res.SyncedKeys, res.BigKeysSplit, res.SkippedExisting, res.FailedKeys, res.ElapsedMS)
	if res.FailedKeys > 0 {
		os.Exit(1)
	}
}

func waitAndPrintCLIJob(ctx context.Context, mgr *syncer.Manager, jobID string) {
	finalJob, err := mgr.WaitJob(ctx, jobID, func(ev syncer.JobEvent) {
		fmt.Printf("\r[%s] %.1f%% (%d/%d 片) | 速率 %d 行/秒 | +%d ~%d -%d %s",
			ev.Status, ev.ProgressPct, ev.DoneChunks, ev.TotalChunks, ev.RowsPerSec,
			ev.InsertedRows, ev.UpdatedRows, ev.DeletedRows, ev.Message)
	})
	fmt.Println()
	if err != nil {
		log.Fatalf("等待任务结束失败: %v", err)
	}
	fmt.Printf("任务结束: id=%s status=%s done=%d/%d failed=%d ins=%d upd=%d del=%d\n",
		finalJob.ID, finalJob.Status, finalJob.DoneChunks, finalJob.TotalChunks, finalJob.FailedChunks,
		finalJob.InsertedRows, finalJob.UpdatedRows, finalJob.DeletedRows)
	switch finalJob.Status {
	case "DONE":
		return
	case "PAUSED":
		fmt.Printf("断点已保存，稍后可执行：harmony-parity sync --resume %s\n", finalJob.ID)
		os.Exit(130)
	default:
		if finalJob.ErrorSummary != "" {
			fmt.Fprintf(os.Stderr, "失败原因: %s\n", finalJob.ErrorSummary)
		}
		fmt.Fprintf(os.Stderr, "可修复后重试失败分片：harmony-parity sync --resume %s --retry-failed\n", finalJob.ID)
		os.Exit(1)
	}
}

func mustLoadProfile(path string) *config.JobProfile {
	if strings.TrimSpace(path) == "" {
		log.Fatal("请通过 -f 指定 YAML 任务模板文件")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		log.Fatalf("读取模板文件失败: %v", err)
	}
	prof, err := config.ParseProfileYAML(raw)
	if err != nil {
		log.Fatalf("解析模板失败: %v", err)
	}
	return prof
}

func mustOpenCLIEnv(dataDir string) (*store.Store, secret.Store, *driver.Registry, func()) {
	dbPath := filepath.Join(dataDir, "harmony-parity.db")
	migrateLegacyStateDB(dbPath)
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("打开本地状态库失败 (%s): %v", dbPath, err)
	}
	return st, secret.NewKeyringStore(), buildDriverRegistry(), func() { _ = st.Close() }
}

func mustLoadPair(ctx context.Context, st *store.Store, prof *config.JobProfile) (*model.Connection, *model.Connection) {
	srcConn, err := st.GetConnectionByName(ctx, prof.Source.Connection)
	if err != nil {
		log.Fatalf("在本地连接池中找不到源连接「%s」: %v", prof.Source.Connection, err)
	}
	dstConn, err := st.GetConnectionByName(ctx, prof.Target.Connection)
	if err != nil {
		log.Fatalf("在本地连接池中找不到目标连接「%s」: %v", prof.Target.Connection, err)
	}
	return srcConn, dstConn
}

func resolveSchemaName(explicit string, conn *model.Connection) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit)
	}
	if conn.DatabaseName != "" {
		return conn.DatabaseName
	}
	if conn.Dialect == model.DialectPostgres {
		return "public"
	}
	return ""
}

func makeCLISyncOpener(reg *driver.Registry, sec secret.Store, srcID, dstID string) syncer.SessionOpener {
	return func(ctx context.Context, conn *model.Connection) (syncer.SyncSession, func(), error) {
		side := ""
		if conn.ID != "" {
			if conn.ID == srcID {
				side = "SRC"
			} else if conn.ID == dstID {
				side = "DST"
			}
		}
		sess, cleanup, err := openCLISession(ctx, reg, sec, conn, side)
		if err != nil {
			return nil, nil, err
		}
		ss, ok := sess.(syncer.SyncSession)
		if !ok {
			cleanup()
			return nil, nil, fmt.Errorf("驱动 %s 不支持关系型同步", conn.Dialect)
		}
		return ss, cleanup, nil
	}
}

func openCLISession(ctx context.Context, reg *driver.Registry, sec secret.Store, conn *model.Connection, envSide string) (driver.Session, func(), error) {
	password := ""
	if envSide != "" {
		if v := os.Getenv("HARMONY_PARITY_" + envSide + "_PASSWORD"); v != "" {
			password = v
		} else if v := os.Getenv("DBPARITY_" + envSide + "_PASSWORD"); v != "" {
			password = v
		}
	}
	if password == "" && conn.HasSecret && conn.SecretRef != "" {
		pw, err := sec.Get(conn.SecretRef)
		if err != nil && !errors.Is(err, secret.ErrNotFound) {
			return nil, nil, fmt.Errorf("读取钥匙串密码失败: %w", err)
		}
		password = pw
	}

	resolved := driver.ResolvedConnConfig{
		Dialect:      conn.Dialect,
		Host:         conn.Host,
		Port:         conn.Port,
		DatabaseName: conn.DatabaseName,
		OracleMode:   conn.OracleMode,
		RedisDB:      conn.RedisDB,
		Username:     conn.Username,
		Password:     password,
		TLS:          conn.TLS,
	}

	var tun *tunnel.Tunnel
	if conn.SSH != nil && conn.SSH.Enabled {
		sshPw := ""
		if envSide != "" {
			sshPw = os.Getenv("HARMONY_PARITY_" + envSide + "_SSH_PASSWORD")
			if sshPw == "" {
				sshPw = os.Getenv("DBPARITY_" + envSide + "_SSH_PASSWORD")
			}
		}
		if sshPw == "" {
			sshPw, _ = sec.Get("conn:" + conn.ID + ":ssh_password")
		}
		sshPassphrase, _ := sec.Get("conn:" + conn.ID + ":ssh_passphrase")
		var err error
		tun, err = tunnel.Open(ctx, tunnel.Config{
			Host:           conn.SSH.Host,
			Port:           conn.SSH.Port,
			Username:       conn.SSH.Username,
			AuthType:       conn.SSH.AuthType,
			Password:       sshPw,
			PrivateKeyPath: conn.SSH.PrivateKeyPath,
			Passphrase:     sshPassphrase,
			TargetHost:     conn.Host,
			TargetPort:     conn.Port,
		})
		if err != nil {
			return nil, nil, err
		}
		resolved.Host = tun.LocalHost()
		resolved.Port = tun.LocalPort()
	}

	connector, err := reg.Get(conn.Dialect)
	if err != nil {
		if tun != nil {
			_ = tun.Close()
		}
		return nil, nil, err
	}
	sess, err := connector.Open(ctx, resolved)
	if err != nil {
		if tun != nil {
			_ = tun.Close()
		}
		return nil, nil, err
	}
	return sess, func() {
		_ = sess.Close()
		if tun != nil {
			_ = tun.Close()
		}
	}, nil
}
