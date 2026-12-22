package config

import (
	"errors"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
)

var keyName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// ConsultantConfig configures one separate, tool-less advice request.
// Prices are list prices in USD per million tokens and are only used for a
// conservative preflight estimate. The provider response usage is reported
// separately when it is available.
type ConsultantConfig struct {
	Enabled         bool    `json:"enabled,omitempty"`
	Endpoint        string  `json:"endpoint,omitempty"`
	Model           string  `json:"model,omitempty"`
	KeyEnv          string  `json:"keyEnv,omitempty"`
	EnvFile         string  `json:"envFile,omitempty"`
	TimeoutMs       int     `json:"timeoutMs,omitempty"`
	MaxPacketChars  int     `json:"maxPacketChars,omitempty"`
	MaxOutputTokens int     `json:"maxOutputTokens,omitempty"`
	MaxUSD          float64 `json:"maxUsd,omitempty"`
	InputUSDPerM    float64 `json:"inputUsdPerMillion,omitempty"`
	OutputUSDPerM   float64 `json:"outputUsdPerMillion,omitempty"`
}

// Validate checks fields needed to make a manual consultant request.
func (c ConsultantConfig) Validate() error {
	if !c.Enabled {
		return nil
	}
	if c.Endpoint == "" || c.Model == "" {
		return errors.New("consultant: endpoint and model are required when enabled")
	}
	if strings.ContainsAny(c.Endpoint, "{}") {
		return errors.New("consultant.endpoint: placeholders are not supported; use keyEnv for Authorization")
	}
	if c.EnvFile != "" && c.KeyEnv == "" {
		return errors.New("consultant.envFile requires keyEnv")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return errors.New("consultant.endpoint: want https://host/path or a loopback http URL")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopbackHost(u.Hostname()) {
			return errors.New("consultant.endpoint: want https://host/path or a loopback http URL")
		}
	default:
		return errors.New("consultant.endpoint: want https://host/path or a loopback http URL")
	}
	if c.TimeoutMs < 0 || c.MaxPacketChars < 0 || c.MaxOutputTokens < 0 {
		return errors.New("consultant: timeoutMs, maxPacketChars and maxOutputTokens cannot be negative")
	}
	if c.MaxPacketChars > 64*1024 || c.MaxOutputTokens > 64_000 {
		return errors.New("consultant: maxPacketChars exceeds 65536 or maxOutputTokens exceeds 64000")
	}
	if c.MaxUSD <= 0 || c.InputUSDPerM <= 0 || c.OutputUSDPerM <= 0 {
		return errors.New("consultant: maxUsd and both input/output prices must be positive")
	}
	if c.EnvFile != "" && !filepath.IsAbs(c.EnvFile) && !strings.HasPrefix(c.EnvFile, "~/") {
		return errors.New("consultant.envFile: must be absolute or start with ~/")
	}
	if c.KeyEnv != "" && !keyName.MatchString(c.KeyEnv) {
		return errors.New("consultant.keyEnv: must contain an uppercase environment-variable name")
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	return host == "127.0.0.1" || host == "::1"
}

// Limits applies conservative defaults to optional request bounds.
func (c ConsultantConfig) Limits() ConsultantConfig {
	if c.TimeoutMs == 0 {
		c.TimeoutMs = 30_000
	}
	if c.MaxPacketChars == 0 {
		c.MaxPacketChars = 12_000
	}
	if c.MaxOutputTokens == 0 {
		c.MaxOutputTokens = 1_500
	}
	return c
}
