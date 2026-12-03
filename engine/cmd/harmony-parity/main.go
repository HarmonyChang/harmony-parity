package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/api"
	"github.com/HarmonyChang/harmony-parity/engine/internal/driver"
	mysqldrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/mysql"
	oracledrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/oracle"
	pgdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/postgres"
	redisdrv "github.com/HarmonyChang/harmony-parity/engine/internal/driver/redis"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

const version = "0.4.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "serve":
		runServe(os.Args[2:])
	case "agent":
		runAgent(os.Args[2:])
	case "diff":
		runDiffCLI(os.Args[2:])
	case "sync":
		runSyncOrCloneCLI(os.Args[2:], false)
	case "clone":
		runSyncOrCloneCLI(os.Args[2:], true)
	case "profile":
		runProfileCmd(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("harmony-parity %s\n", version)
	default:
		printUsage()
		os.Exit(2)
	}
}

func printUsage() {
	fmt.Println("HarmonyParity -- 同构数据库结构对比与亿级数据同步引擎")
	fmt.Println()
	fmt.Println("用法:")
	fmt.Println("  harmony-parity serve [--addr 127.0.0.1:18420] [--data-dir ~/.harmony-parity]")
	fmt.Println("  harmony-parity agent --listen 0.0.0.0:18421 --token <secret>")
	fmt.Println("  harmony-parity diff -f <job.yaml> [--apply] [--confirm-target <name>]")
	fmt.Println("  harmony-parity sync -f <job.yaml> [--confirm-target <name>]")
	fmt.Println("  harmony-parity sync --resume <job-id> [--retry-failed]")
	fmt.Println("  harmony-parity clone -f <job.yaml> [--confirm-target <name>]")
	fmt.Println("  harmony-parity profile validate -f <job.yaml>")
	fmt.Println("  harmony-parity version")
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	addr := fs.String("addr", "127.0.0.1:18420", "本地监听地址（强制绑定回环地址 127.0.0.1 / localhost / ::1）")
	jsonReady := fs.Bool("json-ready", false, "向 stdout 输出单行 JSON 就绪握手信息（供原生桌面宿主托管）")
	watchStdin := fs.Bool("watch-stdin", false, "监听 stdin EOF，当宿主 App 退出或异常崩溃时立即优雅关闭引擎")
	dataDir := fs.String("data-dir", defaultDataDir(), "SQLite 状态库数据目录")
	tokenFlag := fs.String("token", "", "可选固定会话令牌（留空则自动生成 256-bit 随机令牌）")
	_ = fs.Parse(args)

	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		log.Fatalf("无效监听地址: %s", *addr)
	}
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		log.Fatalf("Local Engine 仅允许监听回环地址 (127.0.0.1 / localhost / ::1)，如需远程跳板机部署请使用 harmony-parity agent，当前输入: %s", *addr)
	}

	token := strings.TrimSpace(*tokenFlag)
	if token == "" {
		token, err = api.GenerateSessionToken()
		if err != nil {
			log.Fatal(err)
		}
	}

	dbPath := filepath.Join(*dataDir, "harmony-parity.db")
	migrateLegacyStateDB(dbPath)
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("初始化状态库失败: %v", err)
	}
	defer st.Close()

	reg := buildDriverRegistry()
	srv := api.NewServer(api.ServerOptions{
		Version:      version,
		Mode:         "local",
		SessionToken: token,
		LocalOnly:    true,
	}, st, secret.NewKeyringStore(), reg)

	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("监听 %s 失败: %v", *addr, err)
	}

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	actualAddr := ln.Addr().String()
	if *jsonReady {
		line, _ := json.Marshal(map[string]any{
			"ready":    true,
			"base_url": "http://" + actualAddr,
			"version":  version,
			"db_path":  dbPath,
			"drivers":  reg.Dialects(),
		})
		fmt.Println(string(line))
	} else {
		fmt.Printf("HarmonyParity Local Engine (%s) 已启动\n", version)
		fmt.Printf("状态库路径: %s\n", dbPath)
		fmt.Printf("已注册驱动: %v\n", reg.Dialects())
		fmt.Printf("API 监听地址: http://%s (令牌: %s)\n", actualAddr, token)
	}

	serveWithGracefulShutdown(httpServer, ln, *watchStdin)
}

func runAgent(args []string) {
	fs := flag.NewFlagSet("agent", flag.ExitOnError)
	listen := fs.String("listen", "127.0.0.1:18421", "Remote Agent 监听地址")
	dataDir := fs.String("data-dir", defaultDataDir(), "状态库数据目录")
	defaultTok := os.Getenv("HARMONY_PARITY_AGENT_TOKEN")
	if defaultTok == "" {
		defaultTok = os.Getenv("DBPARITY_AGENT_TOKEN")
	}
	tokenFlag := fs.String("token", defaultTok, "Remote Agent 访问令牌（必填）")
	_ = fs.Parse(args)

	token := strings.TrimSpace(*tokenFlag)
	if len(token) < 16 {
		log.Fatal("启动 Remote Agent 必须提供长度不少于 16 位的 --token（或设置 HARMONY_PARITY_AGENT_TOKEN 环境变量）")
	}

	dbPath := filepath.Join(*dataDir, "harmony-parity-agent.db")
	st, err := store.Open(dbPath)
	if err != nil {
		log.Fatalf("初始化 Agent 状态库失败: %v", err)
	}
	defer st.Close()

	reg := buildDriverRegistry()
	srv := api.NewServer(api.ServerOptions{
		Version:      version,
		Mode:         "agent",
		SessionToken: token,
		LocalOnly:    false,
	}, st, secret.NewMemoryStore(), reg)

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("Agent 监听 %s 失败: %v", *listen, err)
	}

	httpServer := &http.Server{
		Handler:           srv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	fmt.Printf("HarmonyParity Remote Agent (%s) 监听于 %s\n", version, ln.Addr().String())
	serveWithGracefulShutdown(httpServer, ln, false)
}

func buildDriverRegistry() *driver.Registry {
	reg := driver.NewRegistry()
	reg.Register(mysqldrv.NewConnector())
	reg.Register(pgdrv.NewConnector())
	reg.Register(oracledrv.NewConnector())
	reg.Register(redisdrv.NewConnector())
	return reg
}

func defaultDataDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".harmony-parity"
	}
	return filepath.Join(home, ".harmony-parity")
}

// migrateLegacyStateDB 在首次从旧名 DBParity 升级至 HarmonyParity 时，非破坏性复制历史连接与审计状态库
func migrateLegacyStateDB(targetDBPath string) {
	if _, err := os.Stat(targetDBPath); err == nil {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	legacyDB := filepath.Join(home, ".dbparity", "dbparity.db")
	if _, err := os.Stat(legacyDB); err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(targetDBPath), 0o700); err != nil {
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		src := legacyDB + suffix
		dst := targetDBPath + suffix
		data, err := os.ReadFile(src)
		if err != nil {
			continue
		}
		_ = os.WriteFile(dst, data, 0o600)
	}
}

func serveWithGracefulShutdown(srv *http.Server, ln net.Listener, watchStdin bool) {
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	stdinClosed := make(chan struct{})
	if watchStdin {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			close(stdinClosed)
		}()
	}

	select {
	case err := <-errCh:
		log.Fatalf("服务异常退出: %v", err)
	case <-sigCh:
	case <-stdinClosed:
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = srv.Shutdown(ctx)
}
