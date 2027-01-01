package commands

import (
	"strings"
	"testing"
)

func TestParseStaticExportArgs(t *testing.T) {
	t.Parallel()

	cfg, err := parseStaticExportArgs(nil)
	if err != nil {
		t.Fatalf("default parsing failed: %v", err)
	}
	if cfg.Dir != "." || cfg.Out != "dist" || cfg.BasePath != "/" || cfg.Force || len(cfg.Routes) != 0 {
		t.Errorf("unexpected defaults: %+v", cfg)
	}

	cfg, err = parseStaticExportArgs([]string{
		"--dir", "/tmp/app",
		"--out", "public",
		"--base-path", "/repo",
		"--route", "/",
		"--route", "/about",
		"--force",
	})
	if err != nil {
		t.Fatalf("flag parsing failed: %v", err)
	}
	if cfg.Dir != "/tmp/app" || cfg.Out != "public" || cfg.BasePath != "/repo" || !cfg.Force {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if len(cfg.Routes) != 2 || cfg.Routes[0] != "/" || cfg.Routes[1] != "/about" {
		t.Errorf("unexpected routes: %v", cfg.Routes)
	}
}

func TestParseStaticExportArgsRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	for _, flag := range []string{"--dir", "--out", "--base-path", "--route"} {
		t.Run(flag+" missing value", func(t *testing.T) {
			t.Parallel()
			if _, err := parseStaticExportArgs([]string{flag}); err == nil || !strings.Contains(err.Error(), "requires a value") {
				t.Errorf("error = %v, want missing-value error", err)
			}
			if _, err := parseStaticExportArgs([]string{flag, "--force"}); err == nil || !strings.Contains(err.Error(), "requires a value") {
				t.Errorf("error = %v, want missing-value error before another flag", err)
			}
		})
	}
	if _, err := parseStaticExportArgs([]string{"--unknown"}); err == nil || !strings.Contains(err.Error(), "unknown argument") {
		t.Errorf("unknown flag error = %v", err)
	}
	if _, err := parseStaticExportArgs([]string{"extra"}); err == nil || !strings.Contains(err.Error(), "unknown argument") {
		t.Errorf("positional argument error = %v", err)
	}
}

func TestExportRejectsUnknownSubcommand(t *testing.T) {
	t.Parallel()

	err := Export([]string{"dynamic"})
	if err == nil || !strings.Contains(err.Error(), "unknown export subcommand") {
		t.Fatalf("Export error = %v, want unknown-subcommand error", err)
	}
}
