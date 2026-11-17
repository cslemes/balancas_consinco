package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/cslemes/balancas_consinco/internal/config"
	"github.com/cslemes/balancas_consinco/internal/consinco"
	"github.com/cslemes/balancas_consinco/internal/pdvworker"
	"github.com/gofrs/flock"
	_ "github.com/sijms/go-ora/v2"
	"github.com/spf13/cobra"
)

func init() {
	var interval, timeout time.Duration
	var store int
	var checkpoint string

	execute := func(cmd *cobra.Command, once bool) error {
		if once && store <= 0 {
			return errors.New("informe --loja com um número positivo")
		}
		cfg, err := config.LoadConfig(cfgFile)
		if err != nil {
			return err
		}
		if cmd.Flags().Changed("interval") {
			cfg.Oracle.Interval = interval.String()
		}
		if cmd.Flags().Changed("oracle-timeout") {
			cfg.Oracle.Timeout = timeout.String()
		}
		if cmd.Flags().Changed("checkpoint") {
			if strings.TrimSpace(checkpoint) == "" {
				return errors.New("--checkpoint deve indicar um arquivo")
			}
			cfg.Oracle.Checkpoint, err = filepath.Abs(checkpoint)
			if err != nil {
				return err
			}
		}
		run, cleanup, err := prepareOracle(cfg, store, dryRunFlag)
		if err != nil {
			return err
		}
		defer cleanup()
		ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return run(ctx)
	}

	oracle := &cobra.Command{
		Use: "oracle", Short: "Exporta cargas Toledo no Consinco e entrega por SFTP",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return execute(cmd, false) },
	}
	oracle.PersistentFlags().DurationVar(&interval, "interval", 2*time.Minute, "Intervalo entre ciclos Oracle")
	oracle.PersistentFlags().DurationVar(&timeout, "oracle-timeout", 5*time.Minute, "Timeout da consulta, exportação ou entrega por loja")
	oracle.PersistentFlags().StringVar(&checkpoint, "checkpoint", "oracle-checkpoint.json", "Caminho do checkpoint Oracle")
	run := &cobra.Command{
		Use: "run", Short: "Exporta e entrega a carga avulsa de uma loja",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return execute(cmd, true) },
	}
	run.Flags().IntVar(&store, "loja", 0, "Número da loja")
	oracle.AddCommand(run)
	rootCmd.AddCommand(oracle)
}

// prepareOracle shares the pool, checkpoint lock and loop between CLI and service.
func prepareOracle(cfg *config.Config, store int, dryRun bool) (func(context.Context) error, func(), error) {
	oracleCfg := cfg.Oracle
	interval, err := time.ParseDuration(oracleCfg.Interval)
	if err != nil || interval <= 0 {
		return nil, nil, errors.New("oracle.interval deve ser uma duração positiva")
	}
	timeout, err := time.ParseDuration(oracleCfg.Timeout)
	if err != nil || timeout <= 0 {
		return nil, nil, errors.New("oracle.timeout deve ser uma duração positiva")
	}
	checkpoint := oracleCfg.Checkpoint
	if strings.TrimSpace(checkpoint) == "" {
		return nil, nil, errors.New("oracle.checkpoint deve indicar um arquivo")
	}
	if cfg.SourceFile != "" && !filepath.IsAbs(checkpoint) {
		checkpoint = filepath.Join(filepath.Dir(cfg.SourceFile), checkpoint)
	}
	dsn, err := url.Parse(oracleCfg.DSN)
	if err != nil || dsn.Scheme != "oracle" || dsn.Hostname() == "" || dsn.Path == "" {
		return nil, nil, errors.New("configure oracle.dsn no formato oracle://host:1521/servico")
	}
	user, password := oracleCfg.User, oracleCfg.Password
	if user == "" || password == "" {
		return nil, nil, errors.New("configure oracle.user e oracle.password")
	}
	dsn.User = url.UserPassword(user, password)
	auditUser := oracleCfg.AuditUser
	if auditUser == "" {
		auditUser = user
	}

	db, err := sql.Open("oracle", dsn.String())
	if err != nil {
		return nil, nil, errors.New("não foi possível inicializar o driver Oracle")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(5 * time.Minute)
	db.SetConnMaxLifetime(30 * time.Minute)

	var lock *flock.Flock
	if !dryRun {
		if err := cfg.Validate(); err != nil {
			db.Close()
			return nil, nil, err
		}
		if cfg.Sync.DryRun {
			db.Close()
			return nil, nil, errors.New("use --dry-run para simular o fluxo Oracle")
		}
		lock = flock.New(checkpoint + ".lock")
		locked, err := lock.TryLock()
		if err != nil {
			lock.Close()
			db.Close()
			return nil, nil, fmt.Errorf("travar checkpoint: %w", err)
		}
		if !locked {
			lock.Close()
			db.Close()
			return nil, nil, errors.New("checkpoint já está em uso por outra execução")
		}
	}

	cleanup := func() {
		db.Close()
		if lock != nil {
			lock.Close()
		}
	}
	return func(ctx context.Context) error {
		worker := pdvworker.Worker{
			Oracle: consinco.Oracle{DB: db, User: auditUser},
			Config: cfg, StatePath: checkpoint, Timeout: timeout,
		}
		if store != 0 || dryRun {
			return worker.Cycle(ctx, store, dryRun)
		}
		sftpTimer := time.NewTicker(time.Duration(cfg.Sync.IntervalSeconds) * time.Second)
		defer sftpTimer.Stop()
		oracleTimer := time.NewTimer(0)
		defer oracleTimer.Stop()
		delay := interval
		for {
			select {
			case <-ctx.Done():
				return nil
			case <-oracleTimer.C:
				err := worker.Cycle(ctx, 0, false)
				if ctx.Err() != nil {
					return nil
				}
				if err != nil {
					slog.Error("ciclo Oracle falhou", "erro", err, "nova_tentativa_em", delay)
				} else {
					delay = interval
				}
				oracleTimer.Reset(delay)
				if err != nil && delay < 10*time.Minute {
					delay = min(delay*2, 10*time.Minute)
				}
			case <-sftpTimer.C:
				if err := worker.SweepSFTP(ctx); err != nil && ctx.Err() == nil {
					slog.Error("varredura SFTP falhou", "erro", err)
				}
			}
		}
	}, cleanup, nil
}
