// Package config loads service configuration from environment variables.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Config struct {
	Mode                                                                   string
	Port                                                                   int
	BasicUser, BasicPass                                                   string
	SimEnabled                                                             bool
	MetaToken, MetaPhoneID, MetaAppSecret, MetaVerifyToken, MetaAPIVersion string
	TplPing, TplApproval, TplUpdate, TplLang                               string
	UsersFile, StockFile, StockURL, DBPath                                 string
	EtaStockDays, EtaPurchaseDays, WindowHours                             int
}

// Load builds a Config from getenv, applying defaults and validating.
func Load(getenv func(string) string) (Config, error) {
	str := func(k, def string) string {
		if v := strings.TrimSpace(getenv(k)); v != "" {
			return v
		}
		return def
	}
	var errs []error
	num := func(k string, def int) int {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			return def
		}
		n, err := strconv.Atoi(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: invalid integer %q", k, v))
			return def
		}
		return n
	}
	boolean := func(k string, def bool) bool {
		v := strings.TrimSpace(getenv(k))
		if v == "" {
			return def
		}
		b, err := strconv.ParseBool(v)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: invalid bool %q", k, v))
			return def
		}
		return b
	}

	c := Config{
		Mode:            str("MODE", "sim"),
		Port:            num("PORT", 8080),
		BasicUser:       str("BASIC_AUTH_USER", "admin"),
		BasicPass:       str("BASIC_AUTH_PASS", ""),
		SimEnabled:      boolean("SIM_ENABLED", true),
		MetaToken:       str("META_ACCESS_TOKEN", ""),
		MetaPhoneID:     str("META_PHONE_NUMBER_ID", ""),
		MetaAppSecret:   str("META_APP_SECRET", ""),
		MetaVerifyToken: str("META_VERIFY_TOKEN", ""),
		MetaAPIVersion:  str("META_API_VERSION", "v23.0"),
		TplPing:         str("TPL_PING", "hello_world"),
		TplApproval:     str("TPL_APPROVAL", ""),
		TplUpdate:       str("TPL_UPDATE", ""),
		TplLang:         str("TPL_LANG", "ro"),
		UsersFile:       str("USERS_FILE", "users.yaml"),
		StockFile:       str("STOCK_FILE", "stock.yaml"),
		StockURL:        str("STOCK_URL", "http://127.0.0.1:8080/dummy/stock"),
		DBPath:          str("DB_PATH", "data/demo.db"),
		EtaStockDays:    num("ETA_STOCK_DAYS", 2),
		EtaPurchaseDays: num("ETA_PURCHASE_DAYS", 5),
		WindowHours:     num("WINDOW_HOURS", 24),
	}

	switch c.Mode {
	case "sim":
	case "meta", "both":
		var missing []string
		for name, v := range map[string]string{
			"META_ACCESS_TOKEN": c.MetaToken, "META_PHONE_NUMBER_ID": c.MetaPhoneID,
			"META_APP_SECRET": c.MetaAppSecret, "META_VERIFY_TOKEN": c.MetaVerifyToken,
		} {
			if v == "" {
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			errs = append(errs, fmt.Errorf("MODE=%s requires %s", c.Mode, strings.Join(missing, ", ")))
		}
	default:
		errs = append(errs, fmt.Errorf("MODE: unknown value %q (sim, meta, both)", c.Mode))
	}
	if c.SimEnabled && c.BasicPass == "" {
		errs = append(errs, errors.New("BASIC_AUTH_PASS must be set while SIM_ENABLED"))
	}
	if len(errs) > 0 {
		return Config{}, errors.Join(errs...)
	}
	return c, nil
}
