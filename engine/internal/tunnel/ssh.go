package tunnel

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"
)

type Config struct {
	Host           string
	Port           int
	Username       string
	AuthType       string // password | private_key
	Password       string
	PrivateKeyPath string
	Passphrase     string
	TargetHost     string
	TargetPort     int
}

// Tunnel 维护一条本地 127.0.0.1 随机端口到目标数据库的 SSH 端口转发通道。
// 通过本地回环端口映射，MySQL / PostgreSQL / Oracle / Redis 四个纯 Go 驱动均可统一透传。
type Tunnel struct {
	client    *ssh.Client
	listener  net.Listener
	localPort int
	target    string

	closeOnce sync.Once
	done      chan struct{}
}

func Open(ctx context.Context, cfg Config) (*Tunnel, error) {
	authMethods, err := buildAuthMethods(cfg)
	if err != nil {
		return nil, err
	}

	sshPort := cfg.Port
	if sshPort <= 0 {
		sshPort = 22
	}

	sshConfig := &ssh.ClientConfig{
		User:            cfg.Username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(), // M1 补充 known_hosts 与交互式指纹确认
		Timeout:         10 * time.Second,
	}

	bastionAddr := net.JoinHostPort(cfg.Host, fmt.Sprintf("%d", sshPort))
	var dialer net.Dialer
	rawConn, err := dialer.DialContext(ctx, "tcp", bastionAddr)
	if err != nil {
		return nil, fmt.Errorf("连接 SSH 跳板机失败 (%s): %w", bastionAddr, err)
	}

	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, bastionAddr, sshConfig)
	if err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("SSH 握手或认证失败: %w", err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("监听本地隧道端口失败: %w", err)
	}

	tcpAddr, ok := listener.Addr().(*net.TCPAddr)
	if !ok {
		_ = listener.Close()
		_ = client.Close()
		return nil, fmt.Errorf("无法解析本地隧道监听端口")
	}

	t := &Tunnel{
		client:    client,
		listener:  listener,
		localPort: tcpAddr.Port,
		target:    net.JoinHostPort(cfg.TargetHost, fmt.Sprintf("%d", cfg.TargetPort)),
		done:      make(chan struct{}),
	}

	go t.acceptLoop()
	return t, nil
}

func (t *Tunnel) LocalHost() string {
	return "127.0.0.1"
}

func (t *Tunnel) LocalPort() int {
	return t.localPort
}

func (t *Tunnel) Close() error {
	var firstErr error
	t.closeOnce.Do(func() {
		close(t.done)
		if err := t.listener.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
		if err := t.client.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	})
	return firstErr
}

func (t *Tunnel) acceptLoop() {
	for {
		localConn, err := t.listener.Accept()
		if err != nil {
			select {
			case <-t.done:
				return
			default:
				return
			}
		}
		go t.forward(localConn)
	}
}

func (t *Tunnel) forward(localConn net.Conn) {
	defer localConn.Close()

	remoteConn, err := t.client.Dial("tcp", t.target)
	if err != nil {
		return
	}
	defer remoteConn.Close()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(remoteConn, localConn)
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(localConn, remoteConn)
	}()
	wg.Wait()
}

func buildAuthMethods(cfg Config) ([]ssh.AuthMethod, error) {
	if cfg.AuthType == "password" {
		if cfg.Password == "" {
			return nil, fmt.Errorf("SSH 密码不能为空")
		}
		// 同时支持常规 password 与 PAM keyboard-interactive（许多跳板机/云主机仅开启后者）
		kb := ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			answers := make([]string, len(questions))
			for i := range questions {
				answers[i] = cfg.Password
			}
			return answers, nil
		})
		return []ssh.AuthMethod{ssh.Password(cfg.Password), kb}, nil
	}

	keyPath := expandHome(cfg.PrivateKeyPath)
	if keyPath == "" {
		return nil, fmt.Errorf("SSH 私钥路径不能为空")
	}
	keyBytes, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("读取 SSH 私钥失败 (%s): %w", keyPath, err)
	}

	var signer ssh.Signer
	if cfg.Passphrase != "" {
		signer, err = ssh.ParsePrivateKeyWithPassphrase(keyBytes, []byte(cfg.Passphrase))
	} else {
		signer, err = ssh.ParsePrivateKey(keyBytes)
	}
	if err != nil {
		return nil, fmt.Errorf("解析 SSH 私钥失败: %w", err)
	}
	return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
}

func expandHome(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[2:])
}
