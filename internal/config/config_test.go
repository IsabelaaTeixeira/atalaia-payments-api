package config_test

import (
	"strings"
	"testing"

	"github.com/IsabelaaTeixeira/atalaia-payments-api/internal/config"
)

func lookup(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func TestDefaults(t *testing.T) {
	c, err := config.Load(lookup(map[string]string{"DATABASE_URL": "postgres://db", "QUEUE_URL": "http://queue"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.PublicAddr != ":8080" || c.InternalAddr != ":8081" {
		t.Errorf("addresses = %s and %s", c.PublicAddr, c.InternalAddr)
	}
}

func TestMissingSettingsAreAllReported(t *testing.T) {
	_, err := config.Load(lookup(nil))
	if err == nil || !strings.Contains(err.Error(), "DATABASE_URL") || !strings.Contains(err.Error(), "QUEUE_URL") {
		t.Errorf("err = %v, want both names", err)
	}
}
