package cmd

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"VPN_server/internal/app"
	"VPN_server/internal/config"

	"github.com/spf13/cobra"
)

const version = "0.1.0"

type rootOptions struct {
	configPath string
	checkOnly  bool
	verbose    bool
}

func Execute() error {
	opts := &rootOptions{}

	rootCmd := &cobra.Command{
		Use:           "vpn-server",
		Short:         "Personal VLESS + Reality server with runtime user management",
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runRoot(cmd.Context(), opts)
		},
	}

	rootCmd.PersistentFlags().StringVarP(&opts.configPath, "config", "c", "config.json", "Path to config file")
	rootCmd.PersistentFlags().BoolVar(&opts.checkOnly, "check", false, "Validate config and exit")
	rootCmd.PersistentFlags().BoolVarP(&opts.verbose, "verbose", "v", false, "Enable verbose startup logs")

	return rootCmd.Execute()
}

func runRoot(ctx context.Context, opts *rootOptions) error {
	cfg, err := config.Load(opts.configPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	if opts.verbose {
		log.Printf("using config file: %s", opts.configPath)
		cfg.Server.LogLevel = "info"
	}

	if opts.checkOnly {
		log.Printf("config is valid: %s", opts.configPath)
		return nil
	}

	service, err := app.New(opts.configPath, cfg)
	if err != nil {
		return fmt.Errorf("create service: %w", err)
	}

	runCtx, cancel := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := service.Start(runCtx); err != nil {
		return fmt.Errorf("start service: %w", err)
	}

	<-runCtx.Done()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), cfg.API.ShutdownTimeout())
	defer shutdownCancel()

	if err := service.Stop(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("stop service: %w", err)
	}

	return nil
}
