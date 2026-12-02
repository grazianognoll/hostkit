package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

type config struct {
	Origin string `json:"api_url"`
	Key    string `json:"api_key"`
}

func configPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", errors.New("could not locate configuration directory")
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "hostkit", "config.json"), nil
}

func loadConfig(path string) (config, error) {
	env := config{os.Getenv("HOSTKIT_API_URL"), os.Getenv("HOSTKIT_API_KEY")}
	if env.Origin != "" && env.Key != "" {
		return env, nil
	}
	data, err := panelclient.ReadSecret(path)
	if err != nil {
		return config{}, errors.New("set HOSTKIT_API_URL and HOSTKIT_API_KEY or run hostkit login with a private config file")
	}
	var cfg config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return config{}, errors.New("invalid configuration file")
	}
	if env.Origin != "" && env.Origin != cfg.Origin && env.Key == "" {
		return config{}, errors.New("set HOSTKIT_API_KEY when overriding the configured panel origin")
	}
	if env.Origin != "" {
		cfg.Origin = env.Origin
	}
	if env.Key != "" {
		cfg.Key = env.Key
	}
	if cfg.Key == "" {
		return config{}, errors.New("missing API key")
	}
	return cfg, nil
}

func saveConfig(path string, cfg config) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err = json.NewEncoder(f).Encode(cfg); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
