package config

import "testing"

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestConfigMetaRequiresSecrets(t *testing.T) {
	_, err := Load(env(map[string]string{
		"MODE": "meta", "META_ACCESS_TOKEN": "t", "META_PHONE_NUMBER_ID": "p",
		"META_VERIFY_TOKEN": "v", "META_APP_SECRET": "", "SIM_ENABLED": "false",
	}))
	if err == nil {
		t.Fatal("expected error")
	}
}

func TestConfigDefaults(t *testing.T) {
	c, err := Load(env(map[string]string{"BASIC_AUTH_PASS": "x"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Mode != "sim" || c.Port != 8080 || !c.SimEnabled || c.MetaAPIVersion != "v23.0" ||
		c.TplPing != "hello_world" || c.TplLang != "ro" || c.DBPath != "data/demo.db" ||
		c.UsersFile != "users.yaml" || c.StockFile != "stock.yaml" ||
		c.StockURL != "http://127.0.0.1:8080/dummy/stock" ||
		c.EtaStockDays != 2 || c.EtaPurchaseDays != 5 || c.WindowHours != 24 ||
		c.BasicUser != "admin" {
		t.Fatalf("%+v", c)
	}
	c, err = Load(env(map[string]string{"BASIC_AUTH_PASS": "x", "BASIC_AUTH_USER": "boss"}))
	if err != nil || c.BasicUser != "boss" {
		t.Fatalf("BASIC_AUTH_USER override: %q %v", c.BasicUser, err)
	}
}

func TestConfigBasicPassRequired(t *testing.T) {
	if _, err := Load(env(nil)); err == nil {
		t.Fatal("expected error for empty BASIC_AUTH_PASS with sim enabled")
	}
}
