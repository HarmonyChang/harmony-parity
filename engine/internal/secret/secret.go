package secret

import (
	"errors"
	"sync"

	"github.com/zalando/go-keyring"
)

const (
	keyringService       = "com.harmonychang.harmonyparity.secrets"
	legacyKeyringService = "com.dbparity.secrets"
)

var ErrNotFound = errors.New("secret not found")

// Store 负责凭证隔离存储，确保明文密码不进入 SQLite、日志或前端
type Store interface {
	Set(ref, value string) error
	Get(ref string) (string, error)
	Delete(ref string) error
}

// KeyringStore 使用操作系统原生钥匙串（macOS Keychain / Windows Credential Manager / Linux Secret Service），零 CGO
type KeyringStore struct {
	service       string
	legacyService string
}

func NewKeyringStore() *KeyringStore {
	return &KeyringStore{
		service:       keyringService,
		legacyService: legacyKeyringService,
	}
}

func (k *KeyringStore) Set(ref, value string) error {
	return keyring.Set(k.service, ref, value)
}

func (k *KeyringStore) Get(ref string) (string, error) {
	val, err := keyring.Get(k.service, ref)
	if err == nil {
		return val, nil
	}
	if errors.Is(err, keyring.ErrNotFound) && k.legacyService != "" {
		// 平滑兼容历史 DBParity 钥匙串条目，首次读取时自动镜像到新服务名下
		if legacyVal, lErr := keyring.Get(k.legacyService, ref); lErr == nil {
			_ = keyring.Set(k.service, ref, legacyVal)
			return legacyVal, nil
		}
		return "", ErrNotFound
	}
	return val, err
}

func (k *KeyringStore) Delete(ref string) error {
	err := keyring.Delete(k.service, ref)
	if k.legacyService != "" {
		_ = keyring.Delete(k.legacyService, ref)
	}
	if errors.Is(err, keyring.ErrNotFound) {
		return nil
	}
	return err
}

// MemoryStore 用于单元测试及无桌面钥匙串守护进程的纯内存场景
type MemoryStore struct {
	mu   sync.RWMutex
	data map[string]string
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{data: make(map[string]string)}
}

func (m *MemoryStore) Set(ref, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.data[ref] = value
	return nil
}

func (m *MemoryStore) Get(ref string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	v, ok := m.data[ref]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *MemoryStore) Delete(ref string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, ref)
	return nil
}
