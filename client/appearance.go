package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// Keep the appearance.json fields used by earlier Windows installations.
type appearanceConfig struct {
	FontFamily       string `json:"font_family"`
	FontSizeDelta    int    `json:"font_size_delta"`
	DesktopMonospace bool   `json:"desktop_monospace,omitempty"`
	Neu              struct {
		Tone      int    `json:"tone"`
		AccentHex string `json:"accent_hex"`
		Depth     int    `json:"depth"`
		Radius    int    `json:"radius"`
	} `json:"neu"`
}

func (cfg appearanceConfig) normalized() appearanceConfig {
	cfg.FontSizeDelta = min(1, max(-1, cfg.FontSizeDelta))
	cfg.Neu.Tone = min(3, max(0, cfg.Neu.Tone))
	cfg.Neu.Depth = min(2, max(0, cfg.Neu.Depth))
	cfg.Neu.Radius = min(2, max(0, cfg.Neu.Radius))
	value := strings.TrimPrefix(cfg.Neu.AccentHex, "#")
	if _, err := hex.DecodeString(value); err == nil && len(value) == 6 {
		cfg.Neu.AccentHex = "#" + value
	} else {
		cfg.Neu.AccentHex = ""
	}
	return cfg
}

func (s *deviceStore) readAppearance() appearanceConfig {
	var defaults appearanceConfig
	defaults.Neu.Depth, defaults.Neu.Radius = 1, 1
	cfg := defaults
	if data, err := os.ReadFile(filepath.Join(filepath.Dir(s.path), "appearance.json")); err == nil && json.Unmarshal(data, &cfg) == nil {
		return cfg.normalized()
	}
	return defaults
}

func (s *deviceStore) saveAppearance(cfg *appearanceConfig) error {
	if cfg == nil {
		return errors.New("缺少外观设置")
	}
	dir := filepath.Dir(s.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	data, err := json.Marshal(cfg.normalized())
	if err != nil {
		return err
	}
	return saveFile(filepath.Join(dir, "appearance.json"), data)
}
