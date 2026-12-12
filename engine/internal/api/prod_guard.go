package api

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/scrypt"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/secret"
)

const (
	prodPasscodeHashRef  = "security:prod-passcode-hash"
	prodBiometricFlagRef = "security:prod-biometric-enabled"
	prodUnlockTTL        = 2 * time.Minute
	minProdPasscodeLen   = 6
)

type prodUnlockEntry struct {
	TargetConnID string
	Action       string
	Method       string // passcode | biometric
	ExpiresAt    time.Time
}

// prodUnlockStore 管理生产操作一次性短时解锁票据（绑定目标连接、单次消费即失效）
type prodUnlockStore struct {
	mu      sync.Mutex
	entries map[string]prodUnlockEntry
}

func newProdUnlockStore() *prodUnlockStore {
	return &prodUnlockStore{
		entries: make(map[string]prodUnlockEntry),
	}
}

func (p *prodUnlockStore) Issue(targetConnID, action, method string) (string, error) {
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("生成解锁票据失败: %w", err)
	}
	token := hex.EncodeToString(raw)

	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.pruneLocked(now)
	p.entries[token] = prodUnlockEntry{
		TargetConnID: targetConnID,
		Action:       action,
		Method:       method,
		ExpiresAt:    now.Add(prodUnlockTTL),
	}
	return token, nil
}

// Consume 校验并立即消费一次性解锁票据，防止重放或跨连接滥用
func (p *prodUnlockStore) Consume(token, targetConnID string) (string, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	p.pruneLocked(now)

	entry, ok := p.entries[token]
	if !ok {
		return "", false
	}
	if entry.TargetConnID != targetConnID || now.After(entry.ExpiresAt) {
		return "", false
	}
	delete(p.entries, token)
	return entry.Method, true
}

func (p *prodUnlockStore) pruneLocked(now time.Time) {
	for k, v := range p.entries {
		if now.After(v.ExpiresAt) {
			delete(p.entries, k)
		}
	}
}

func hashProdPasscode(passcode string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("生成随机盐失败: %w", err)
	}
	dk, err := scrypt.Key([]byte(passcode), salt, 32768, 8, 1, 32)
	if err != nil {
		return "", fmt.Errorf("派生密码哈希失败: %w", err)
	}
	return fmt.Sprintf("v1$%s$%s", hex.EncodeToString(salt), hex.EncodeToString(dk)), nil
}

func verifyProdPasscodeHash(passcode, encoded string) bool {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 3 || parts[0] != "v1" {
		return false
	}
	salt, err := hex.DecodeString(parts[1])
	if err != nil || len(salt) == 0 {
		return false
	}
	expectedDK, err := hex.DecodeString(parts[2])
	if err != nil || len(expectedDK) == 0 {
		return false
	}
	actualDK, err := scrypt.Key([]byte(passcode), salt, 32768, 8, 1, len(expectedDK))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(actualDK, expectedDK) == 1
}

func (s *Server) prodGuardStatus() (configured bool, biometricEnabled bool, err error) {
	hash, gErr := s.secrets.Get(prodPasscodeHashRef)
	if gErr != nil && !errors.Is(gErr, secret.ErrNotFound) {
		return false, false, gErr
	}
	configured = strings.TrimSpace(hash) != ""

	bioFlag, bErr := s.secrets.Get(prodBiometricFlagRef)
	if bErr != nil && !errors.Is(bErr, secret.ErrNotFound) {
		return configured, false, bErr
	}
	biometricEnabled = configured && strings.EqualFold(strings.TrimSpace(bioFlag), "true")
	return configured, biometricEnabled, nil
}

func (s *Server) verifyStoredProdPasscode(passcode string) (bool, error) {
	hash, err := s.secrets.Get(prodPasscodeHashRef)
	if errors.Is(err, secret.ErrNotFound) || strings.TrimSpace(hash) == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return verifyProdPasscodeHash(passcode, hash), nil
}

// validateWriteAccess 校验目标库是否允许写入：
// 1. 始终禁止对开启 read_only_lock 的目标写入；
// 2. 生产库（prod）支持一次性 prod_unlock_token（由专用密码或 macOS 指纹解锁签发），
//    同时也向后兼容无头 CLI 传入完全匹配的 confirm_target_name。
func (s *Server) validateWriteAccess(dst *model.Connection, confirmTargetName, prodUnlockToken string) error {
	if dst == nil {
		return errors.New("目标连接不能为空")
	}
	if dst.ReadOnlyLock {
		return fmt.Errorf("目标连接「%s」已启用只读锁，禁止作为写入目标端", dst.Name)
	}
	if dst.EnvTag != model.EnvProd {
		return nil
	}
	if strings.TrimSpace(prodUnlockToken) != "" {
		if _, ok := s.prodUnlocks.Consume(prodUnlockToken, dst.ID); ok {
			return nil
		}
		return fmt.Errorf("生产环境解锁票据无效或已过期，请重新验证专用密码或指纹")
	}
	if strings.TrimSpace(confirmTargetName) == dst.Name {
		return nil
	}
	return fmt.Errorf("目标连接「%s」为生产环境，请先通过专用安全密码或 macOS 指纹解锁（CLI 模式可传 --confirm-target）", dst.Name)
}

func (s *Server) handleGetProdGuardStatus(w http.ResponseWriter, _ *http.Request) {
	configured, biometricEnabled, err := s.prodGuardStatus()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("读取生产安全锁状态失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"configured":        configured,
		"biometric_enabled": biometricEnabled,
	})
}

func (s *Server) handleConfigureProdGuard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPasscode   string `json:"current_passcode"`
		NewPasscode       string `json:"new_passcode"`
		BiometricEnabled  bool   `json:"biometric_enabled"`
		BiometricVerified bool   `json:"biometric_verified"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	configured, existingBio, err := s.prodGuardStatus()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("读取生产安全锁状态失败: %v", err))
		return
	}

	if configured {
		// 修改密码或切换指纹开关前，必须验证当前专用密码（或在已启用指纹时通过本机指纹验证）
		verified := false
		if req.CurrentPasscode != "" {
			ok, vErr := s.verifyStoredProdPasscode(req.CurrentPasscode)
			if vErr != nil {
				writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("校验当前密码失败: %v", vErr))
				return
			}
			verified = ok
		} else if req.BiometricVerified && existingBio && s.opts.Mode == "local" {
			verified = true
		}
		if !verified {
			writeJSONError(w, http.StatusForbidden, "当前专用密码不正确，无法修改生产安全设置")
			return
		}
	}

	newPass := strings.TrimSpace(req.NewPasscode)
	if !configured && len(newPass) < minProdPasscodeLen {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("首次设置生产专用密码长度不能少于 %d 位", minProdPasscodeLen))
		return
	}
	if newPass != "" {
		if len(newPass) < minProdPasscodeLen {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("新专用密码长度不能少于 %d 位", minProdPasscodeLen))
			return
		}
		hashed, hErr := hashProdPasscode(newPass)
		if hErr != nil {
			writeJSONError(w, http.StatusInternalServerError, hErr.Error())
			return
		}
		if err := s.secrets.Set(prodPasscodeHashRef, hashed); err != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("写入系统钥匙串失败: %v", err))
			return
		}
	}

	bioVal := "false"
	if req.BiometricEnabled {
		bioVal = "true"
	}
	if err := s.secrets.Set(prodBiometricFlagRef, bioVal); err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("保存指纹解锁偏好失败: %v", err))
		return
	}

	summary := "配置生产环境专用安全密码"
	if configured && newPass == "" {
		summary = fmt.Sprintf("更新生产环境指纹解锁设置 (biometric=%v)", req.BiometricEnabled)
	} else if configured {
		summary = fmt.Sprintf("修改生产环境专用安全密码 (biometric=%v)", req.BiometricEnabled)
	} else {
		summary = fmt.Sprintf("首次启用生产环境专用安全密码 (biometric=%v)", req.BiometricEnabled)
	}
	s.recordAudit(r.Context(), "", "security.prod_guard_config", model.RiskSafe, summary, 0, "SUCCESS")

	writeJSON(w, http.StatusOK, map[string]any{
		"configured":        true,
		"biometric_enabled": req.BiometricEnabled,
	})
}

func (s *Server) handleUnlockProdGuard(w http.ResponseWriter, r *http.Request) {
	var req struct {
		TargetConnID      string `json:"target_conn_id"`
		Action            string `json:"action"`
		Passcode          string `json:"passcode"`
		BiometricVerified bool   `json:"biometric_verified"`
	}
	if err := decodeJSON(r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	targetConnID := strings.TrimSpace(req.TargetConnID)
	if targetConnID == "" {
		writeJSONError(w, http.StatusBadRequest, "缺少 target_conn_id")
		return
	}
	action := strings.TrimSpace(req.Action)
	if action == "" {
		action = "prod_write"
	}

	conn, err := s.store.GetConnection(r.Context(), targetConnID)
	if err != nil {
		writeJSONError(w, http.StatusNotFound, "目标连接不存在")
		return
	}

	configured, biometricEnabled, err := s.prodGuardStatus()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("读取生产安全锁状态失败: %v", err))
		return
	}
	if !configured {
		writeJSONError(w, http.StatusPreconditionRequired, "尚未设置生产环境专用安全密码，请先完成设置")
		return
	}

	method := ""
	if req.BiometricVerified {
		if s.opts.Mode != "local" || !biometricEnabled {
			writeJSONError(w, http.StatusForbidden, "当前未开启指纹解锁，请使用专用安全密码验证")
			return
		}
		method = "biometric"
	} else {
		ok, vErr := s.verifyStoredProdPasscode(req.Passcode)
		if vErr != nil {
			writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("校验专用密码失败: %v", vErr))
			return
		}
		if !ok {
			s.recordAudit(r.Context(), "", "security.prod_unlock", model.RiskWarn,
				fmt.Sprintf("生产安全解锁失败（密码错误）：目标=%s, 操作=%s", conn.Name, action), 0, "FAILED")
			writeJSONError(w, http.StatusForbidden, "生产专用密码错误，请重试")
			return
		}
		method = "passcode"
	}

	unlockToken, err := s.prodUnlocks.Issue(conn.ID, action, method)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	s.recordAudit(r.Context(), "", "security.prod_unlock", model.RiskWarn,
		fmt.Sprintf("通过%s解锁生产库「%s」操作权限（%s）", map[string]string{"biometric": " macOS 指纹", "passcode": "专用安全密码"}[method], conn.Name, action),
		0, "SUCCESS")

	writeJSON(w, http.StatusOK, map[string]any{
		"unlock_token":   unlockToken,
		"target_conn_id": conn.ID,
		"method":         method,
		"expires_in_sec": int(prodUnlockTTL.Seconds()),
	})
}
