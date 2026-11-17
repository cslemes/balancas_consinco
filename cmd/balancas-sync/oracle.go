package main

import (
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"os/signal"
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
		oracleCfg := cfg.Oracle
		interval, timeout, checkpoint := interval, timeout, checkpoint
		if !cmd.Flags().Changed("interval") {
			interval, err = time.ParseDuration(oracleCfg.Interval)
			if err != nil {
				return fmt.Errorf("oracle.interval: %w", err)
			}
		}
		if !cmd.Flags().Changed("oracle-timeout") {
			timeout, err = time.ParseDuration(oracleCfg.Timeout)
			if err != nil {
				return fmt.Errorf("oracle.timeout: %w", err)
			}
		}
		if !cmd.Flags().Changed("checkpoint") {
			checkpoint = oracleCfg.Checkpoint
		}
		if strings.TrimSpace(checkpoint) == "" {
			return errors.New("oracle.checkpoint deve indicar um arquivo")
		}

		if interval <= 0 || timeout <= 0 {
			return errors.New("intervalo e timeout devem ser positivos")
		}
		dsn, err := url.Parse(oracleCfg.DSN)
		if err != nil || dsn.Scheme != "oracle" || dsn.Hostname() == "" || dsn.Path == "" {
			return errors.New("configure oracle.dsn no formato oracle://host:1521/servico")
		}
		user, password := oracleCfg.User, oracleCfg.Password
		if user == "" || password == "" {
			return errors.New("configure oracle.user e oracle.password")
		}
		dsn.User = url.UserPassword(user, password)
		auditUser := oracleCfg.AuditUser
		if auditUser == "" {
			auditUser = user
		}

		if !dryRunFlag {
			if err := cfg.Validate(); err != nil {
				return err
			}
			if cfg.Sync.DryRun {
				return errors.New("use --dry-run para simular o fluxo Oracle")
			}
			lock := flock.New(checkpoint + ".lock")
			locked, err := lock.TryLock()
			if err != nil {
				return fmt.Errorf("travar checkpoint: %w", err)
			}
			if !locked {
				return errors.New("checkpoint já está em uso por outra execução")
			}
			defer lock.Close()
		}

		db, err := sql.Open("oracle", dsn.String())
		if err != nil {
			return errors.New("não foi possível inicializar o driver Oracle")
		}
		defer db.Close()
		db.SetMaxOpenConns(1)
		db.SetMaxIdleConns(1)
		db.SetConnMaxIdleTime(5 * time.Minute)
		db.SetConnMaxLifetime(30 * time.Minute)

		ctx, cancel := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		worker := pdvworker.Worker{
			Oracle: consinco.Oracle{DB: db, User: auditUser},
			Config: cfg, StatePath: checkpoint, Timeout: timeout,
		}
		delay := interval
		for {
			err := worker.Cycle(ctx, store, dryRunFlag)
			if once || dryRunFlag {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			if err != nil {
				slog.Error("ciclo Oracle falhou", "erro", err, "nova_tentativa_em", delay)
			} else {
				delay = interval
			}
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			if err != nil && delay < 10*time.Minute {
				delay = min(delay*2, 10*time.Minute)
			}
		}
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
