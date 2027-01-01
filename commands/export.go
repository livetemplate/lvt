package commands

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/livetemplate/lvt/internal/exporter"
)

// Export handles static site export commands.
func Export(args []string) error {
	if ShowHelpIfRequested(args, printExportHelp) {
		return nil
	}
	if len(args) == 0 {
		printExportHelp()
		return nil
	}
	if err := ValidatePositionalArg(args[0], "subcommand"); err != nil {
		return err
	}
	if args[0] != "static" {
		return fmt.Errorf("unknown export subcommand: %s\n\nAvailable subcommands:\n  static  Export GET pages and assets as a static site", args[0])
	}

	cfg, err := parseStaticExportArgs(args[1:])
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	result, err := exporter.Run(ctx, cfg)
	if err != nil {
		return fmt.Errorf("static export failed: %w", err)
	}
	fmt.Printf("Static export complete: %s\n", result.Dir)
	fmt.Printf("Exported %d files (%d bytes).\n", result.Files, result.Bytes)
	fmt.Println("Publish the contents of this directory with your static host.")
	return nil
}

func parseStaticExportArgs(args []string) (exporter.Config, error) {
	cfg := exporter.Config{Dir: ".", Out: "dist", BasePath: "/"}
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--dir", "--out", "--base-path", "--route":
			flag := args[i]
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				return exporter.Config{}, fmt.Errorf("%s requires a value", flag)
			}
			i++
			switch flag {
			case "--dir":
				cfg.Dir = args[i]
			case "--out":
				cfg.Out = args[i]
			case "--base-path":
				cfg.BasePath = args[i]
			case "--route":
				cfg.Routes = append(cfg.Routes, args[i])
			}
		case "--force":
			cfg.Force = true
		default:
			return exporter.Config{}, fmt.Errorf("unknown argument: %s", args[i])
		}
	}
	return cfg, nil
}
