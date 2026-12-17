package ine

import (
	"encoding/json"
	"fmt"
	"os"
)

// Config is the content of config.json, the same file the Python version used.
type Config struct {
	Username string `json:"username"`
	Password string `json:"password"`
	JWTToken string `json:"jwt_token"`
}

// LoadConfig reads the config file at path. A missing file yields an empty
// Config and an error satisfying errors.Is(err, os.ErrNotExist).
func LoadConfig(path string) (Config, error) {
	var cfg Config
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parsing %s: %w", path, err)
	}
	return cfg, nil
}

// SaveConfig writes cfg to path. A new file is created readable by its owner only.
func SaveConfig(path string, cfg Config) error {
	data, err := json.MarshalIndent(cfg, "", "    ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o600)
}
