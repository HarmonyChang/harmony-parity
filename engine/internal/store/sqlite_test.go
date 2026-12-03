package store

import (
	"context"
	"testing"
	"time"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestStoreConnectionAndAuditLifecycle(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open memory sqlite failed: %v", err)
	}
	defer st.Close()

	ctx := context.Background()
	now := time.Now().UTC()

	conn := &model.Connection{
		ID:           "conn-1",
		Name:         "orders-prod",
		Dialect:      model.DialectPostgres,
		EnvTag:       model.EnvProd,
		ReadOnlyLock: true,
		Host:         "10.0.1.5",
		Port:         5432,
		DatabaseName: "orders",
		Username:     "readonly",
		SecretRef:    "conn:conn-1:password",
		HasSecret:    true,
		SSH: &model.SSHConfig{
			Enabled:        true,
			Host:           "bastion.internal",
			Port:           22,
			Username:       "ops",
			AuthType:       "private_key",
			PrivateKeyPath: "~/.ssh/id_ed25519",
		},
		CreatedAt: now,
		UpdatedAt: now,
	}

	if err := st.CreateConnection(ctx, conn); err != nil {
		t.Fatalf("CreateConnection failed: %v", err)
	}

	got, err := st.GetConnection(ctx, "conn-1")
	if err != nil {
		t.Fatalf("GetConnection failed: %v", err)
	}
	if got.Name != "orders-prod" || !got.ReadOnlyLock || got.SSH == nil || !got.SSH.Enabled {
		t.Fatalf("unexpected loaded connection: %+v", got)
	}

	list, err := st.ListConnections(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListConnections expected 1 item, got %d, err=%v", len(list), err)
	}

	if err := st.AppendAuditLog(ctx, &model.AuditLog{
		ID:                 "audit-1",
		Phase:              "connection.create",
		RiskLevel:          model.RiskSafe,
		StatementOrSummary: "create prod connection",
		AffectedRows:       0,
		Status:             "SUCCESS",
		ExecutedAt:         now,
	}); err != nil {
		t.Fatalf("AppendAuditLog failed: %v", err)
	}

	logs, err := st.ListAuditLogs(ctx, 10)
	if err != nil || len(logs) != 1 {
		t.Fatalf("ListAuditLogs expected 1 item, got %d, err=%v", len(logs), err)
	}

	if err := st.DeleteConnection(ctx, "conn-1"); err != nil {
		t.Fatalf("DeleteConnection failed: %v", err)
	}
	if _, err := st.GetConnection(ctx, "conn-1"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}
