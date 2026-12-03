package importer

import (
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestParseNavicatNCX(t *testing.T) {
	sample := []byte(`<?xml version="1.0" encoding="UTF-8"?>
<Connections Ver="1.1">
  <Connection ConnectionName="订单生产库" ConnType="MYSQL" Host="10.0.1.10" Port="3306" Database="orders" UserName="ro_user" Password="ENC_VALUE" SSL="true" SSH="true" SSH_Host="bastion.corp" SSH_Port="2222" SSH_UserName="ops" SSH_AuthenMethod="PublicKey" SSH_PrivateKey="~/.ssh/id_ed25519" />
  <Connection ConnectionName="pg-staging" ConnType="PGSQL" Host="10.0.2.20" Port="5432" Database="analytics" UserName="postgres" />
  <Connection ConnectionName="erp-oracle" ConnType="OCI" Host="10.0.3.30" Port="1521" OraConnType="SERVICE_NAME" ServiceName="ORCLPDB1" UserName="erp" />
  <Connection ConnectionName="cache-dev" ConnType="REDIS" Host="127.0.0.1" Port="6379" Database="2" />
  <Connection ConnectionName="local-sqlite" ConnType="SQLITE" Host="/tmp/test.db" />
</Connections>`)

	existing := map[string]bool{"pg-staging": true}
	res, err := ParseNavicatNCX(sample, existing)
	if err != nil {
		t.Fatalf("ParseNavicatNCX failed: %v", err)
	}
	if len(res.Items) != 4 {
		t.Fatalf("expected 4 supported items, got %d", len(res.Items))
	}
	if len(res.Skipped) != 1 || res.Skipped[0].SourceType != "SQLITE" {
		t.Fatalf("expected 1 skipped SQLITE item, got %+v", res.Skipped)
	}

	// 验证生产库识别 + 自动只读锁 + SSH + 零明文密码
	mysqlItem := res.Items[0]
	if mysqlItem.Payload.Dialect != model.DialectMySQL || mysqlItem.Payload.EnvTag != model.EnvProd || !mysqlItem.Payload.ReadOnlyLock {
		t.Fatalf("unexpected mysql prod item: %+v", mysqlItem.Payload)
	}
	if mysqlItem.Payload.Password != "" {
		t.Fatal("must not populate proprietary encrypted password")
	}
	if mysqlItem.Payload.SSH == nil || !mysqlItem.Payload.SSH.Enabled || mysqlItem.Payload.SSH.Port != 2222 {
		t.Fatalf("unexpected ssh config: %+v", mysqlItem.Payload.SSH)
	}

	// 验证重名检测
	if !res.Items[1].DuplicateName || res.Items[1].Payload.EnvTag != model.EnvStaging {
		t.Fatalf("expected pg-staging duplicate & staging, got %+v", res.Items[1])
	}

	// 验证 Oracle ServiceName
	ora := res.Items[2].Payload
	if ora.Dialect != model.DialectOracle || ora.OracleMode != "service_name" || ora.DatabaseName != "ORCLPDB1" {
		t.Fatalf("unexpected oracle payload: %+v", ora)
	}

	// 验证 Redis DB
	redis := res.Items[3].Payload
	if redis.Dialect != model.DialectRedis || redis.RedisDB != 2 {
		t.Fatalf("unexpected redis payload: %+v", redis)
	}
}

func TestParseNavicatNCXInvalidXML(t *testing.T) {
	if _, err := ParseNavicatNCX([]byte("<not-valid"), nil); err == nil {
		t.Fatal("expected error for malformed XML")
	}
	if _, err := ParseNavicatNCX([]byte("<OtherRoot/>"), nil); err == nil {
		t.Fatal("expected error for non-Navicat XML")
	}
}
