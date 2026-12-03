package importer

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

type NavicatPreviewItem struct {
	Payload          model.ConnectionPayload `json:"payload"`
	SourceType       string                  `json:"source_type"`
	DuplicateName    bool                    `json:"duplicate_name"`
	PasswordRequired bool                    `json:"password_required"`
}

type NavicatSkippedItem struct {
	Name       string `json:"name"`
	SourceType string `json:"source_type"`
	Reason     string `json:"reason"`
}

type NavicatPreviewResult struct {
	Items   []NavicatPreviewItem `json:"items"`
	Skipped []NavicatSkippedItem `json:"skipped"`
}

// ParseNavicatNCX 解析 Navicat（含 Navicat Premium Lite）导出的标准 .ncx XML 文件。
// 出于安全与开源合规边界，不破解商业软件私有密码密文；导入全部连接参数与 SSH 隧道配置，密码交由用户在钥匙串补填。
func ParseNavicatNCX(rawXML []byte, existingNames map[string]bool) (*NavicatPreviewResult, error) {
	trimmed := bytes.TrimSpace(rawXML)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("文件内容为空")
	}

	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	res := &NavicatPreviewResult{
		Items:   make([]NavicatPreviewItem, 0),
		Skipped: make([]NavicatSkippedItem, 0),
	}

	foundRoot := false
	seenNames := make(map[string]int)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("解析 .ncx XML 失败: %w", err)
		}

		se, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		tag := strings.ToLower(se.Name.Local)
		if tag == "connections" {
			foundRoot = true
			continue
		}
		if tag != "connection" {
			continue
		}

		attrs := make(map[string]string, len(se.Attr))
		for _, a := range se.Attr {
			attrs[strings.ToLower(a.Name.Local)] = strings.TrimSpace(a.Value)
		}

		name := firstNonEmpty(attrs, "connectionname", "name")
		srcType := strings.ToUpper(firstNonEmpty(attrs, "conntype", "servertype", "type"))
		if name == "" {
			name = fmt.Sprintf("%s-%s", strings.ToLower(srcType), firstNonEmpty(attrs, "host", "server"))
		}

		dialect, defaultPort, supported := mapNavicatDialect(srcType)
		if !supported {
			res.Skipped = append(res.Skipped, NavicatSkippedItem{
				Name:       name,
				SourceType: srcType,
				Reason:     fmt.Sprintf("暂不支持的数据库类型 (%s)，当前支持 MySQL / PostgreSQL / Oracle / Redis", srcType),
			})
			continue
		}

		host := firstNonEmpty(attrs, "host", "server", "hostname")
		if host == "" {
			res.Skipped = append(res.Skipped, NavicatSkippedItem{
				Name:       name,
				SourceType: srcType,
				Reason:     "缺少主机地址 (Host)",
			})
			continue
		}

		port := parsePort(firstNonEmpty(attrs, "port"), defaultPort)
		username := firstNonEmpty(attrs, "username", "user")
		dbName := firstNonEmpty(attrs, "database", "databasename", "initialdatabase", "servicename", "sid")

		oracleMode := ""
		if dialect == model.DialectOracle {
			rawOraType := strings.ToUpper(firstNonEmpty(attrs, "oraconntype", "servicetype"))
			if strings.Contains(rawOraType, "SID") || (attrs["sid"] != "" && attrs["servicename"] == "") {
				oracleMode = "sid"
				if dbName == "" {
					dbName = attrs["sid"]
				}
			} else {
				oracleMode = "service_name"
				if attrs["servicename"] != "" {
					dbName = attrs["servicename"]
				}
			}
		}

		redisDB := 0
		if dialect == model.DialectRedis {
			if rawDB := firstNonEmpty(attrs, "database", "redisdb"); rawDB != "" {
				if n, err := strconv.Atoi(rawDB); err == nil && n >= 0 {
					redisDB = n
				}
			}
			dbName = ""
		}

		envTag := inferEnvTag(name, host)
		readOnly := envTag == model.EnvProd

		var sshInput *model.SSHConfigInput
		if isTruthy(attrs["ssh"]) || attrs["ssh_host"] != "" {
			authType := "password"
			if strings.Contains(strings.ToLower(attrs["ssh_authenmethod"]), "key") || attrs["ssh_privatekey"] != "" {
				authType = "private_key"
			}
			sshInput = &model.SSHConfigInput{
				SSHConfig: model.SSHConfig{
					Enabled:        true,
					Host:           attrs["ssh_host"],
					Port:           parsePort(attrs["ssh_port"], 22),
					Username:       attrs["ssh_username"],
					AuthType:       authType,
					PrivateKeyPath: attrs["ssh_privatekey"],
				},
			}
		}

		var tlsCfg *model.TLSConfig
		if isTruthy(attrs["ssl"]) || isTruthy(attrs["usessl"]) {
			// Navicat 未配置独立 CA 证书时默认允许自签证书连接，避免导入后 x509 校验误拦截
			skipVerify := attrs["ssl_ca"] == "" && attrs["ca"] == ""
			tlsCfg = &model.TLSConfig{Enabled: true, SkipVerify: skipVerify}
		}

		// 若文件内本身存在重名，自动附加序号避免冲突
		finalName := name
		if count := seenNames[finalName]; count > 0 {
			finalName = fmt.Sprintf("%s (%d)", name, count+1)
		}
		seenNames[name]++

		dup := existingNames != nil && existingNames[finalName]
		hasSavedPwd := attrs["password"] != ""

		res.Items = append(res.Items, NavicatPreviewItem{
			Payload: model.ConnectionPayload{
				Name:         finalName,
				Dialect:      dialect,
				EnvTag:       envTag,
				ReadOnlyLock: readOnly,
				Host:         host,
				Port:         port,
				DatabaseName: dbName,
				OracleMode:   oracleMode,
				RedisDB:      redisDB,
				Username:     username,
				SSH:          sshInput,
				TLS:          tlsCfg,
			},
			SourceType:       srcType,
			DuplicateName:    dup,
			PasswordRequired: hasSavedPwd || dialect != model.DialectRedis,
		})
	}

	if !foundRoot && len(res.Items) == 0 && len(res.Skipped) == 0 {
		return nil, fmt.Errorf("未识别到有效的 Navicat .ncx 连接根节点 (<Connections>)")
	}
	return res, nil
}

func mapNavicatDialect(srcType string) (model.Dialect, int, bool) {
	switch srcType {
	case "MYSQL", "MARIADB":
		return model.DialectMySQL, 3306, true
	case "PGSQL", "POSTGRESQL", "POSTGRES":
		return model.DialectPostgres, 5432, true
	case "OCI", "ORA", "ORACLE":
		return model.DialectOracle, 1521, true
	case "REDIS":
		return model.DialectRedis, 6379, true
	default:
		return "", 0, false
	}
}

func inferEnvTag(name, host string) model.EnvTag {
	text := strings.ToLower(name + " " + host)
	for _, kw := range []string{"prod", "prd", "生产", "线上", "主库"} {
		if strings.Contains(text, kw) {
			return model.EnvProd
		}
	}
	for _, kw := range []string{"staging", "stage", "uat", "pre", "test", "qa", "测试", "预发"} {
		if strings.Contains(text, kw) {
			return model.EnvStaging
		}
	}
	return model.EnvDev
}

func firstNonEmpty(m map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := m[k]; v != "" {
			return v
		}
	}
	return ""
}

func parsePort(raw string, fallback int) int {
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > 65535 {
		return fallback
	}
	return n
}

func isTruthy(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes":
		return true
	default:
		return false
	}
}
