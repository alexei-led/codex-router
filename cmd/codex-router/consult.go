package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/alexei-led/codex-router/internal/config"
	"github.com/alexei-led/codex-router/internal/consultant"
)

const maxConsultInputBytes = 64 << 10

type consultInput struct {
	Question string `json:"question"`
	Evidence string `json:"evidence,omitempty"`
}

// consult reads one explicit question and optional evidence from stdin.
func (c cli) consult(ctx context.Context, configPath string, args []string) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		_, _ = fmt.Fprintln(c.stdout, "Usage: codex-router [--config PATH] consult < question.json")
		_, _ = fmt.Fprintln(c.stdout, "Provide a JSON object with question and optional evidence strings. Configure the adviser under consultant.")
		return exitOK
	}
	if len(args) != 0 {
		return c.usageError(errors.New("consult takes its question and evidence from JSON stdin"))
	}
	cfg, err := c.loadConfig(configPath)
	if err != nil {
		return c.fail(err)
	}
	if !cfg.Consultant.Enabled {
		return c.fail(errors.New("consultant is disabled in config"))
	}
	input, err := readConsultInput(c.stdin)
	if err != nil {
		return c.fail(err)
	}
	key := c.getenv(cfg.Consultant.KeyEnv)
	if key == "" && cfg.Consultant.EnvFile != "" && cfg.Consultant.KeyEnv != "" {
		home := c.getenv("HOME")
		path := config.ExpandHome(cfg.Consultant.EnvFile, home)
		if !filepath.IsAbs(path) {
			return c.fail(errors.New("consultant envFile must resolve to an absolute path"))
		}
		key, err = config.ReadEnvKey(path, cfg.Consultant.KeyEnv)
		if err != nil {
			return c.fail(fmt.Errorf("consultant credential unavailable: %w", safeCredentialError(err)))
		}
	}
	if cfg.Consultant.KeyEnv != "" && key == "" {
		return c.fail(fmt.Errorf("consultant credential %s is unavailable", cfg.Consultant.KeyEnv))
	}
	client, err := consultant.New(cfg.Consultant, key, nil, nil)
	if err != nil {
		return c.fail(err)
	}
	answer, receipt, err := client.Advise(ctx, consultant.Packet{Question: input.Question, Evidence: input.Evidence})
	if err != nil {
		if receipt.Status != "" {
			_ = json.NewEncoder(c.stderr).Encode(receipt)
		}
		return c.fail(err)
	}
	if _, err := fmt.Fprintln(c.stdout, "Consultant advice (untrusted, not attached to a Codex turn)"); err != nil {
		return c.fail(err)
	}
	if _, err := fmt.Fprintln(c.stdout, answer); err != nil {
		return c.fail(err)
	}
	if err := json.NewEncoder(c.stderr).Encode(receipt); err != nil {
		return c.fail(err)
	}
	if receipt.Status == "over-budget" {
		return exitError
	}
	return exitOK
}

func readConsultInput(in io.Reader) (consultInput, error) {
	var packet consultInput
	data, err := io.ReadAll(io.LimitReader(in, maxConsultInputBytes+1))
	if err != nil {
		return packet, errors.New("cannot read consultant input")
	}
	if len(data) > maxConsultInputBytes {
		return packet, fmt.Errorf("consultant input exceeds %d bytes", maxConsultInputBytes)
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&packet); err != nil {
		return packet, errors.New("consultant input must be JSON with question and optional evidence")
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return packet, errors.New("consultant input must contain one JSON object")
	}
	return packet, nil
}

func safeCredentialError(err error) error {
	if errors.Is(err, config.ErrEnvFileMode) {
		return config.ErrEnvFileMode
	}
	return errors.New("could not read configured key")
}
