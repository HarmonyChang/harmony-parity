package api

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/HarmonyChang/harmony-parity/engine/internal/config"
	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
	"github.com/HarmonyChang/harmony-parity/engine/internal/store"
)

func (s *Server) handleListProfiles(w http.ResponseWriter, r *http.Request) {
	items, err := s.store.ListProfiles(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, fmt.Sprintf("查询任务模板失败: %v", err))
		return
	}
	writeJSON(w, http.StatusOK, items)
}

func (s *Server) handleCreateProfile(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name       string            `json:"name"`
		Kind       string            `json:"kind"`
		SrcConnID  string            `json:"src_conn_id"`
		DstConnID  string            `json:"dst_conn_id"`
		AgentID    string            `json:"agent_id,omitempty"`
		SrcSchema  string            `json:"src_schema,omitempty"`
		DstSchema  string            `json:"dst_schema,omitempty"`
		Tables     []string          `json:"tables,omitempty"`
		ConfigYAML string            `json:"config_yaml,omitempty"`
		SchemaDiff *config.SchemaDiffConfig `json:"schema_diff,omitempty"`
		DataSync   *config.DataSyncConfig   `json:"data_sync,omitempty"`
		RedisSync  *config.RedisSyncConfig  `json:"redis_sync,omitempty"`
		MaskRules  []model.MaskRule  `json:"mask_rules,omitempty"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	var (
		yamlText  string
		parsed    *config.JobProfile
		srcConnID = strings.TrimSpace(body.SrcConnID)
		dstConnID = strings.TrimSpace(body.DstConnID)
		agentID   = strings.TrimSpace(body.AgentID)
		err       error
	)

	if strings.TrimSpace(body.ConfigYAML) != "" {
		parsed, err = config.ParseProfileYAML([]byte(body.ConfigYAML))
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if srcConnID == "" {
			c, err := s.store.GetConnectionByName(r.Context(), parsed.Source.Connection)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("YAML 引用的源连接「%s」不存在，请先创建或导入该连接", parsed.Source.Connection))
				return
			}
			srcConnID = c.ID
		}
		if dstConnID == "" {
			c, err := s.store.GetConnectionByName(r.Context(), parsed.Target.Connection)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("YAML 引用的目标连接「%s」不存在，请先创建或导入该连接", parsed.Target.Connection))
				return
			}
			dstConnID = c.ID
		}
		if agentID == "" && parsed.Agent != "" {
			a, err := s.store.GetAgentByName(r.Context(), parsed.Agent)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("YAML 引用的 Agent 节点「%s」不存在", parsed.Agent))
				return
			}
			agentID = a.ID
		}
		yamlText, err = config.MarshalProfileYAML(parsed)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	} else {
		srcConn, err := s.store.GetConnection(r.Context(), srcConnID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "源连接不存在")
			return
		}
		dstConn, err := s.store.GetConnection(r.Context(), dstConnID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, "目标连接不存在")
			return
		}
		if srcConn.Dialect != dstConn.Dialect {
			writeJSONError(w, http.StatusBadRequest, "模板仅支持同构数据库（源库与目标库类型必须一致）")
			return
		}

		agentName := ""
		if agentID != "" {
			a, err := s.store.GetAgent(r.Context(), agentID)
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, "指定的 Remote Agent 节点不存在")
				return
			}
			agentName = a.Name
		}

		parsed = &config.JobProfile{
			Version:    config.CurrentVersion,
			Name:       strings.TrimSpace(body.Name),
			Kind:       body.Kind,
			Source:     config.EndpointRef{Connection: srcConn.Name, Schema: body.SrcSchema},
			Target:     config.EndpointRef{Connection: dstConn.Name, Schema: body.DstSchema},
			Agent:      agentName,
			Tables:     body.Tables,
			SchemaDiff: body.SchemaDiff,
			DataSync:   body.DataSync,
			RedisSync:  body.RedisSync,
			MaskRules:  body.MaskRules,
		}
		yamlText, err = config.MarshalProfileYAML(parsed)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	now := time.Now().UTC()
	prof := &model.Profile{
		ID:         uuid.NewString(),
		Name:       parsed.Name,
		Kind:       parsed.Kind,
		SrcConnID:  srcConnID,
		DstConnID:  dstConnID,
		AgentID:    agentID,
		ConfigYAML: yamlText,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.store.CreateProfile(r.Context(), prof); err != nil {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("保存任务模板失败（请检查名称是否重复）: %v", err))
		return
	}

	s.recordAudit(r.Context(), "", "profile.create", model.RiskSafe,
		fmt.Sprintf("保存 YAML 任务模板 [%s]: %s (%s -> %s)", prof.Kind, prof.Name, parsed.Source.Connection, parsed.Target.Connection),
		0, "SUCCESS")
	writeJSON(w, http.StatusCreated, prof)
}

func (s *Server) handleImportProfileYAML(w http.ResponseWriter, r *http.Request) {
	var body struct {
		YAML string `json:"yaml"`
	}
	if err := decodeJSON(r, &body); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}
	parsed, err := config.ParseProfileYAML([]byte(body.YAML))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	srcConn, err := s.store.GetConnectionByName(r.Context(), parsed.Source.Connection)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("找不到源连接「%s」，请先在连接池中创建该连接", parsed.Source.Connection))
		return
	}
	dstConn, err := s.store.GetConnectionByName(r.Context(), parsed.Target.Connection)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("找不到目标连接「%s」，请先在连接池中创建该连接", parsed.Target.Connection))
		return
	}
	if srcConn.Dialect != dstConn.Dialect {
		writeJSONError(w, http.StatusBadRequest, "导入失败：源连接与目标连接数据库类型不一致")
		return
	}

	agentID := ""
	if parsed.Agent != "" {
		a, err := s.store.GetAgentByName(r.Context(), parsed.Agent)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, fmt.Sprintf("找不到 Remote Agent 节点「%s」", parsed.Agent))
			return
		}
		agentID = a.ID
	}

	canonical, err := config.MarshalProfileYAML(parsed)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	now := time.Now().UTC()
	prof := &model.Profile{
		ID:         uuid.NewString(),
		Name:       parsed.Name,
		Kind:       parsed.Kind,
		SrcConnID:  srcConn.ID,
		DstConnID:  dstConn.ID,
		AgentID:    agentID,
		ConfigYAML: canonical,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	if err := s.store.CreateProfile(r.Context(), prof); err != nil {
		writeJSONError(w, http.StatusConflict, fmt.Sprintf("导入模板失败（名称「%s」可能已存在）: %v", prof.Name, err))
		return
	}

	s.recordAudit(r.Context(), "", "profile.import", model.RiskSafe,
		fmt.Sprintf("导入 YAML 任务模板: %s (%s)", prof.Name, prof.Kind), 0, "SUCCESS")
	writeJSON(w, http.StatusCreated, prof)
}

func (s *Server) handleExportProfileYAML(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	prof, err := s.store.GetProfile(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "任务模板不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/x-yaml; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", prof.Name+".yaml"))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(prof.ConfigYAML))
}

func (s *Server) handleDeleteProfile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	prof, err := s.store.GetProfile(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusNotFound, "任务模板不存在")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := s.store.DeleteProfile(r.Context(), id); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.recordAudit(r.Context(), "", "profile.delete", model.RiskWarn, fmt.Sprintf("删除任务模板: %s", prof.Name), 0, "SUCCESS")
	w.WriteHeader(http.StatusNoContent)
}
