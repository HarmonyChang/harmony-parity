package config

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/HarmonyChang/harmony-parity/engine/internal/masker"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

const CurrentVersion = 1

var forbiddenSecretKeys = map[string]bool{
	"password":         true,
	"passwd":           true,
	"secret":           true,
	"token":            true,
	"access_token":     true,
	"auth_token":       true,
	"private_key":      true,
	"passphrase":       true,
	"ssh_password":     true,
	"ssh_passphrase":   true,
	"db_password":      true,
	"connection_token": true,
}

type EndpointRef struct {
	Connection string `yaml:"connection" json:"connection"`
	Schema     string `yaml:"schema,omitempty" json:"schema,omitempty"`
}

type SchemaDiffConfig struct {
	IgnoreAutoIncrement bool     `yaml:"ignore_auto_increment,omitempty" json:"ignore_auto_increment,omitempty"`
	IgnoreComments      bool     `yaml:"ignore_comments,omitempty" json:"ignore_comments,omitempty"`
	IgnoreCollation     bool     `yaml:"ignore_collation,omitempty" json:"ignore_collation,omitempty"`
	ApplyRiskLevels     []string `yaml:"apply_risk_levels,omitempty" json:"apply_risk_levels,omitempty"`
}

type DataSyncConfig struct {
	Mode          string `yaml:"mode,omitempty" json:"mode,omitempty"`                   // diff_sync | fast_clone
	ChecksumMode  string `yaml:"checksum_mode,omitempty" json:"checksum_mode,omitempty"` // db_side | engine_stream
	AllowDelete   bool   `yaml:"allow_delete,omitempty" json:"allow_delete,omitempty"`
	Workers       int    `yaml:"workers,omitempty" json:"workers,omitempty"`
	ChunkSize     int64  `yaml:"chunk_size,omitempty" json:"chunk_size,omitempty"`
	MaxRowsPerSec int64  `yaml:"max_rows_per_sec,omitempty" json:"max_rows_per_sec,omitempty"`
	BatchSize     int    `yaml:"batch_size,omitempty" json:"batch_size,omitempty"`
}

type RedisSyncConfig struct {
	Pattern             string `yaml:"pattern,omitempty" json:"pattern,omitempty"`
	ScanCount           int64  `yaml:"scan_count,omitempty" json:"scan_count,omitempty"`
	BigKeyThresholdMB   int64  `yaml:"big_key_threshold_mb,omitempty" json:"big_key_threshold_mb,omitempty"`
	PreserveTTL         *bool  `yaml:"preserve_ttl,omitempty" json:"preserve_ttl,omitempty"`
	SkipExpiringUnderMS int64  `yaml:"skip_expiring_under_ms,omitempty" json:"skip_expiring_under_ms,omitempty"`
	ReplaceExisting     *bool  `yaml:"replace_existing,omitempty" json:"replace_existing,omitempty"`
}

// JobProfile 是桌面端导出与无头 CLI 复用的标准 YAML 任务模板（零明文凭证）
type JobProfile struct {
	Version    int               `yaml:"version" json:"version"`
	Name       string            `yaml:"name" json:"name"`
	Kind       string            `yaml:"kind" json:"kind"` // schema_diff | data_sync | clone | redis_sync
	Source     EndpointRef       `yaml:"source" json:"source"`
	Target     EndpointRef       `yaml:"target" json:"target"`
	Agent      string            `yaml:"agent,omitempty" json:"agent,omitempty"`
	Tables     []string          `yaml:"tables,omitempty" json:"tables,omitempty"`
	SchemaDiff *SchemaDiffConfig `yaml:"schema_diff,omitempty" json:"schema_diff,omitempty"`
	DataSync   *DataSyncConfig   `yaml:"data_sync,omitempty" json:"data_sync,omitempty"`
	RedisSync  *RedisSyncConfig  `yaml:"redis_sync,omitempty" json:"redis_sync,omitempty"`
	MaskRules  []model.MaskRule  `yaml:"mask_rules,omitempty" json:"mask_rules,omitempty"`
}

// ParseProfileYAML 解析并严格校验 YAML 任务模板，拦截任何疑似明文密钥字段
func ParseProfileYAML(raw []byte) (*JobProfile, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, errors.New("YAML 模板内容不能为空")
	}

	var root yaml.Node
	if err := yaml.Unmarshal(raw, &root); err != nil {
		return nil, fmt.Errorf("YAML 语法解析失败: %w", err)
	}
	if err := checkForbiddenKeys(&root); err != nil {
		return nil, err
	}

	var p JobProfile
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&p); err != nil {
		return nil, fmt.Errorf("YAML 字段校验失败: %w", err)
	}

	if err := ValidateAndNormalize(&p); err != nil {
		return nil, err
	}
	return &p, nil
}

// MarshalProfileYAML 规范化并序列化为带安全注释头的标准 YAML
func MarshalProfileYAML(p *JobProfile) (string, error) {
	if p == nil {
		return "", errors.New("模板对象不能为空")
	}
	cp := *p
	if err := ValidateAndNormalize(&cp); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	buf.WriteString("# HarmonyParity Job Profile (零明文凭证：仅引用本地连接名称，密码由系统钥匙串或运行期环境变量提供)\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&cp); err != nil {
		return "", fmt.Errorf("序列化 YAML 失败: %w", err)
	}
	_ = enc.Close()
	return buf.String(), nil
}

func ValidateAndNormalize(p *JobProfile) error {
	if p.Version == 0 {
		p.Version = CurrentVersion
	}
	if p.Version != CurrentVersion {
		return fmt.Errorf("不支持的模板版本 version=%d（当前支持 version: %d）", p.Version, CurrentVersion)
	}

	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return errors.New("模板 name 不能为空")
	}

	p.Kind = strings.ToLower(strings.TrimSpace(p.Kind))
	switch p.Kind {
	case "schema_diff", "data_sync", "clone", "redis_sync":
	default:
		return fmt.Errorf("不支持的任务类型 kind=%q（可选：schema_diff / data_sync / clone / redis_sync）", p.Kind)
	}

	p.Source.Connection = strings.TrimSpace(p.Source.Connection)
	p.Target.Connection = strings.TrimSpace(p.Target.Connection)
	p.Source.Schema = strings.TrimSpace(p.Source.Schema)
	p.Target.Schema = strings.TrimSpace(p.Target.Schema)
	p.Agent = strings.TrimSpace(p.Agent)

	if p.Source.Connection == "" || p.Target.Connection == "" {
		return errors.New("source.connection 与 target.connection 不能为空")
	}

	for i, r := range p.MaskRules {
		if err := masker.ValidateRule(r); err != nil {
			return fmt.Errorf("第 %d 条脱敏规则无效: %w", i+1, err)
		}
	}

	switch p.Kind {
	case "schema_diff":
		if p.SchemaDiff == nil {
			p.SchemaDiff = &SchemaDiffConfig{
				IgnoreAutoIncrement: true,
				IgnoreCollation:     true,
				ApplyRiskLevels:     []string{"SAFE"},
			}
		}
	case "data_sync", "clone":
		if p.DataSync == nil {
			p.DataSync = &DataSyncConfig{}
		}
		if p.Kind == "clone" {
			p.DataSync.Mode = "fast_clone"
		} else if p.DataSync.Mode == "" {
			p.DataSync.Mode = "diff_sync"
		}
		if p.DataSync.Mode != "diff_sync" && p.DataSync.Mode != "fast_clone" {
			return fmt.Errorf("无效的 data_sync.mode=%q（可选：diff_sync / fast_clone）", p.DataSync.Mode)
		}
		if p.DataSync.ChecksumMode == "" {
			p.DataSync.ChecksumMode = "db_side"
		}
		if p.DataSync.ChecksumMode != "db_side" && p.DataSync.ChecksumMode != "engine_stream" {
			return fmt.Errorf("无效的 data_sync.checksum_mode=%q（可选：db_side / engine_stream）", p.DataSync.ChecksumMode)
		}
		if p.DataSync.Workers <= 0 {
			p.DataSync.Workers = 4
		}
		if p.DataSync.Workers > 32 {
			p.DataSync.Workers = 32
		}
		if p.DataSync.ChunkSize <= 0 {
			p.DataSync.ChunkSize = 30000
		}
		if p.DataSync.BatchSize <= 0 {
			p.DataSync.BatchSize = 1000
		}
	case "redis_sync":
		if p.RedisSync == nil {
			p.RedisSync = &RedisSyncConfig{}
		}
		if strings.TrimSpace(p.RedisSync.Pattern) == "" {
			p.RedisSync.Pattern = "*"
		}
		if p.RedisSync.ScanCount <= 0 {
			p.RedisSync.ScanCount = 500
		}
		if p.RedisSync.BigKeyThresholdMB <= 0 {
			p.RedisSync.BigKeyThresholdMB = 10
		}
		if p.RedisSync.PreserveTTL == nil {
			v := true
			p.RedisSync.PreserveTTL = &v
		}
		if p.RedisSync.ReplaceExisting == nil {
			v := true
			p.RedisSync.ReplaceExisting = &v
		}
	}

	return nil
}

func checkForbiddenKeys(node *yaml.Node) error {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			keyNode := node.Content[i]
			valNode := node.Content[i+1]
			keyLower := strings.ToLower(strings.TrimSpace(keyNode.Value))
			if forbiddenSecretKeys[keyLower] {
				return fmt.Errorf("安全红线拦截：YAML 模板严禁包含明文凭证字段 %q（请仅通过 connection 名称引用系统钥匙串托管的连接，或在 CI 中使用环境变量）", keyNode.Value)
			}
			if err := checkForbiddenKeys(valNode); err != nil {
				return err
			}
		}
		return nil
	}
	for _, child := range node.Content {
		if err := checkForbiddenKeys(child); err != nil {
			return err
		}
	}
	return nil
}
