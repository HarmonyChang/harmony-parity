package masker

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

const (
	StrategyPhone  = "phone"
	StrategyEmail  = "email"
	StrategyIDCard = "id_card"
	StrategyName   = "name"
	StrategyHash   = "hash"
	StrategyNull   = "null"
	StrategyFixed  = "fixed"
)

// ValidateRule 校验单条脱敏规则是否合法
func ValidateRule(r model.MaskRule) error {
	if strings.TrimSpace(r.Table) == "" {
		return fmt.Errorf("脱敏规则 table 不能为空（可使用 * 匹配所有表）")
	}
	if strings.TrimSpace(r.Column) == "" {
		return fmt.Errorf("脱敏规则 column 不能为空")
	}
	switch strings.ToLower(strings.TrimSpace(r.Strategy)) {
	case StrategyPhone, StrategyEmail, StrategyIDCard, StrategyName, StrategyHash, StrategyNull, StrategyFixed:
		return nil
	default:
		return fmt.Errorf("不支持的脱敏策略 %q（可选：phone / email / id_card / name / hash / null / fixed）", r.Strategy)
	}
}

// Pipeline 持有编译后的字段脱敏规则，线程安全且无状态，可供多协程并发调用
type Pipeline struct {
	rules []model.MaskRule
}

func NewPipeline(rules []model.MaskRule) (*Pipeline, error) {
	cleaned := make([]model.MaskRule, 0, len(rules))
	for _, r := range rules {
		if err := ValidateRule(r); err != nil {
			return nil, err
		}
		cleaned = append(cleaned, model.MaskRule{
			Table:    strings.ToLower(strings.TrimSpace(r.Table)),
			Column:   strings.ToLower(strings.TrimSpace(r.Column)),
			Strategy: strings.ToLower(strings.TrimSpace(r.Strategy)),
			Salt:     r.Salt,
			Value:    r.Value,
		})
	}
	return &Pipeline{rules: cleaned}, nil
}

// TableMasker 为特定表与列顺序预先绑定列下标映射，避免每行做字符串匹配
type TableMasker struct {
	colRules map[int]model.MaskRule
}

// ForTable 编译某张表的脱敏执行器；若该表无命中规则返回 nil（零开销）
func (p *Pipeline) ForTable(tableName string, cols []string) *TableMasker {
	if p == nil || len(p.rules) == 0 || len(cols) == 0 {
		return nil
	}
	tbl := strings.ToLower(strings.TrimSpace(tableName))
	colIdx := make(map[string]int, len(cols))
	for i, c := range cols {
		colIdx[strings.ToLower(strings.TrimSpace(c))] = i
	}

	matched := make(map[int]model.MaskRule)
	// 先应用通配符规则，再应用精确表名规则（精确表名优先级更高）
	for _, r := range p.rules {
		if r.Table == "*" {
			if idx, ok := colIdx[r.Column]; ok {
				matched[idx] = r
			}
		}
	}
	for _, r := range p.rules {
		if r.Table == tbl {
			if idx, ok := colIdx[r.Column]; ok {
				matched[idx] = r
			}
		}
	}
	if len(matched) == 0 {
		return nil
	}
	return &TableMasker{colRules: matched}
}

// MaskRow 原地生成脱敏后的行副本（不修改调用方底层切片）
func (tm *TableMasker) MaskRow(row []any) []any {
	if tm == nil || len(tm.colRules) == 0 {
		return row
	}
	out := make([]any, len(row))
	copy(out, row)
	for idx, rule := range tm.colRules {
		if idx < len(out) {
			out[idx] = ApplyValue(out[idx], rule)
		}
	}
	return out
}

// ApplyValue 按策略对单个字段值脱敏；NULL 值除 fixed 外均保持 NULL，避免误改变业务语义
func ApplyValue(val any, rule model.MaskRule) any {
	if rule.Strategy == StrategyNull {
		return nil
	}
	if rule.Strategy == StrategyFixed {
		if rule.Value == "" {
			return "***"
		}
		return rule.Value
	}
	if val == nil {
		return nil
	}

	var raw string
	isBytes := false
	switch v := val.(type) {
	case string:
		raw = v
	case []byte:
		raw = string(v)
		isBytes = true
	default:
		raw = fmt.Sprint(v)
	}
	if raw == "" {
		return val
	}

	var masked string
	switch rule.Strategy {
	case StrategyPhone:
		masked = maskPhone(raw)
	case StrategyEmail:
		masked = maskEmail(raw)
	case StrategyIDCard:
		masked = maskIDCard(raw)
	case StrategyName:
		masked = maskName(raw)
	case StrategyHash:
		masked = consistentHash(raw, rule.Salt)
	default:
		return val
	}

	if isBytes {
		return []byte(masked)
	}
	return masked
}

func maskPhone(s string) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	n := len(runes)
	if n >= 11 {
		// 保留前缀（含可能的 +86- 等区号）+ 前 3 位，以及末尾 4 位
		prefixLen := n - 8
		if prefixLen < 3 {
			prefixLen = 3
		}
		return string(runes[:prefixLen]) + "****" + string(runes[n-4:])
	}
	if n >= 7 {
		return string(runes[:3]) + "****" + string(runes[n-2:])
	}
	if n <= 2 {
		return strings.Repeat("*", n)
	}
	return string(runes[:1]) + strings.Repeat("*", n-2) + string(runes[n-1:])
}

func maskEmail(s string) string {
	trimmed := strings.TrimSpace(s)
	at := strings.IndexByte(trimmed, '@')
	if at <= 0 {
		return maskName(trimmed)
	}
	local := []rune(trimmed[:at])
	domain := trimmed[at:]
	if len(local) == 1 {
		return "*" + domain
	}
	return string(local[:1]) + "***" + domain
}

func maskIDCard(s string) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	n := len(runes)
	if n >= 15 {
		return string(runes[:6]) + strings.Repeat("*", n-10) + string(runes[n-4:])
	}
	if n >= 6 {
		return string(runes[:2]) + strings.Repeat("*", n-4) + string(runes[n-2:])
	}
	return strings.Repeat("*", utf8.RuneCountInString(trimmed))
}

func maskName(s string) string {
	trimmed := strings.TrimSpace(s)
	runes := []rune(trimmed)
	n := len(runes)
	if n <= 1 {
		return "*"
	}
	return string(runes[:1]) + strings.Repeat("*", n-1)
}

func consistentHash(s, salt string) string {
	var sum []byte
	if salt != "" {
		mac := hmac.New(sha256.New, []byte(salt))
		_, _ = mac.Write([]byte(s))
		sum = mac.Sum(nil)
	} else {
		h := sha256.Sum256([]byte(s))
		sum = h[:]
	}
	// 16 字节 hex（32 字符），碰撞概率极低且满足常见 varchar(32/64) 长度约束
	return hex.EncodeToString(sum[:16])
}
