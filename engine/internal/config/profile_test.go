package config

import (
	"strings"
	"testing"

	"github.com/HarmonyChang/harmony-parity/engine/internal/model"
)

func TestProfileRoundTripAndMaskValidation(t *testing.T) {
	in := &JobProfile{
		Version: 1,
		Name:    "orders-daily-sync",
		Kind:    "data_sync",
		Source:  EndpointRef{Connection: "orders-prod", Schema: "app_prod"},
		Target:  EndpointRef{Connection: "orders-staging", Schema: "app_staging"},
		Agent:   "idc-bastion-01",
		Tables:  []string{"users", "orders"},
		DataSync: &DataSyncConfig{
			Mode:          "diff_sync",
			ChecksumMode:  "db_side",
			AllowDelete:   false,
			Workers:       8,
			ChunkSize:     30000,
			MaxRowsPerSec: 50000,
		},
		MaskRules: []model.MaskRule{
			{Table: "users", Column: "mobile", Strategy: "phone"},
			{Table: "*", Column: "email", Strategy: "email"},
		},
	}

	yml, err := MarshalProfileYAML(in)
	if err != nil {
		t.Fatalf("MarshalProfileYAML: %v", err)
	}
	if !strings.Contains(yml, "orders-daily-sync") || !strings.Contains(yml, "strategy: phone") {
		t.Fatalf("unexpected YAML output:\n%s", yml)
	}

	parsed, err := ParseProfileYAML([]byte(yml))
	if err != nil {
		t.Fatalf("ParseProfileYAML: %v", err)
	}
	if parsed.Name != in.Name || parsed.Source.Connection != "orders-prod" || parsed.Agent != "idc-bastion-01" {
		t.Fatalf("roundtrip mismatch: %+v", parsed)
	}
	if len(parsed.MaskRules) != 2 || parsed.MaskRules[0].Strategy != "phone" {
		t.Fatalf("mask rules lost on roundtrip: %+v", parsed.MaskRules)
	}
}

func TestProfileRejectsPlaintextSecrets(t *testing.T) {
	badYAML := `
version: 1
name: leaked-secret
kind: data_sync
source:
  connection: prod-mysql
  password: super-secret-password
target:
  connection: dev-mysql
`
	if _, err := ParseProfileYAML([]byte(badYAML)); err == nil {
		t.Fatal("expected ParseProfileYAML to reject plaintext password key")
	} else if !strings.Contains(err.Error(), "安全红线拦截") {
		t.Fatalf("expected security redline message, got: %v", err)
	}
}

func TestProfileRejectsInvalidMaskStrategy(t *testing.T) {
	badYAML := `
version: 1
name: bad-mask
kind: data_sync
source:
  connection: a
target:
  connection: b
mask_rules:
  - table: users
    column: mobile
    strategy: custom_js_eval
`
	if _, err := ParseProfileYAML([]byte(badYAML)); err == nil {
		t.Fatal("expected error for unsupported masking strategy")
	}
}
