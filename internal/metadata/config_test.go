package metadata

import (
	"strings"
	"testing"
)

func TestPoolConfig(t *testing.T) {
	if _, err := PoolConfig(""); err == nil {
		t.Error("empty URL accepted")
	}
	if cfg, err := PoolConfig("postgres://u:p@127.0.0.1:5432/db"); err != nil || cfg.ConnConfig.Database != "db" {
		t.Errorf("valid URL rejected: %v", err)
	}
	_, err := PoolConfig("postgres://u:hunter2@127.0.0.1:notaport/db")
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("want an error without the password, got %v", err)
	}
}
