package pdvworker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cslemes/balancas_consinco/internal/config"
	"github.com/cslemes/balancas_consinco/internal/consinco"
	"github.com/cslemes/balancas_consinco/internal/durablefile"
	"github.com/cslemes/balancas_consinco/internal/service"
)

var activeStores = map[int]bool{1: true, 3: true, 4: true, 6: true, 7: true, 8: true, 9: true, 10: true, 11: true, 12: true, 13: true, 14: true, 15: true, 16: true}

type storeWork struct {
	ID       int
	Exported bool
	Done     bool
	Files    []service.DeliveryFile
}

type state struct {
	Checkpoint int64
	Limit      int64
	Stores     []storeWork
	Manual     *storeWork
}

type Worker struct {
	Oracle    consinco.Oracle
	Config    *config.Config
	StatePath string
	Timeout   time.Duration
}

func (w Worker) Cycle(ctx context.Context, store int, dryRun bool) error {
	s, err := w.readState()
	if err != nil {
		return err
	}
	save := func() error { return writeState(w.StatePath, s) }

	if store != 0 {
		if !activeStores[store] {
			return fmt.Errorf("loja %d fora da lista de lojas ativas", store)
		}
		if dryRun {
			return w.preview(ctx, store)
		}
		if s.Limit != 0 || (s.Manual != nil && s.Manual.ID != store) {
			return errors.New("há uma exportação pendente no checkpoint")
		}
		if s.Manual == nil {
			s.Manual = &storeWork{ID: store}
			if err := save(); err != nil {
				return err
			}
		}
		if err := w.process(ctx, s.Manual, save); err != nil {
			return err
		}
		s.Manual = nil
		return save()
	}

	if s.Manual != nil {
		return fmt.Errorf("retome primeiro a execução avulsa da loja %d", s.Manual.ID)
	}
	if s.Limit == 0 {
		queryCtx, cancel := context.WithTimeout(ctx, w.Timeout)
		defer cancel()
		limit, err := w.Oracle.Latest(queryCtx, s.Checkpoint)
		if err != nil || limit <= s.Checkpoint {
			return err
		}
		if s.Checkpoint == 0 {
			s.Checkpoint = limit
			if !dryRun {
				if err := save(); err != nil {
					return err
				}
			}
			slog.Info("checkpoint inicializado na carga atual", "carga", s.Checkpoint)
			return nil
		}
		changes, err := w.Oracle.Changes(queryCtx, s.Checkpoint, limit)
		if err != nil {
			return err
		}
		s.Limit = limit
		for _, change := range changes {
			if activeStores[change.Store] {
				s.Stores = append(s.Stores, storeWork{ID: change.Store})
				slog.Info("alteração de produtos de balança", "loja", change.Store, "produtos", change.Products, "carga", change.Load)
			}
		}
		if !dryRun {
			if err := save(); err != nil {
				return err
			}
		}
	}
	return w.finishBatch(ctx, &s, dryRun, func(ctx context.Context, store *storeWork) error {
		return w.process(ctx, store, save)
	})
}

func (w Worker) finishBatch(ctx context.Context, s *state, dryRun bool, process func(context.Context, *storeWork) error) error {
	var cycleErr error
	for i := range s.Stores {
		if err := ctx.Err(); err != nil {
			return err
		}
		store := &s.Stores[i]
		if store.Done {
			continue
		}
		if dryRun {
			cycleErr = errors.Join(cycleErr, w.preview(ctx, store.ID))
			continue
		}
		if err := process(ctx, store); err != nil {
			cycleErr = errors.Join(cycleErr, fmt.Errorf("loja %d: %w", store.ID, err))
		}
	}
	if dryRun || cycleErr != nil {
		return cycleErr
	}
	s.Checkpoint, s.Limit, s.Stores = s.Limit, 0, nil
	if err := writeState(w.StatePath, *s); err != nil {
		return err
	}
	slog.Info("checkpoint atualizado", "carga", s.Checkpoint)
	return nil
}

func (w Worker) preview(ctx context.Context, store int) error {
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	segment, err := w.Oracle.Segment(ctx, store)
	if err == nil {
		slog.Info("simulação de exportação", "loja", store, "segmento", segment, "pasta", fmt.Sprintf("BAL%02d", store))
	}
	return err
}

func (w Worker) process(ctx context.Context, store *storeWork, save func() error) error {
	if store.Done {
		return nil
	}
	if !store.Exported {
		exportCtx, cancel := context.WithTimeout(ctx, w.Timeout)
		err := w.Oracle.Export(exportCtx, store.ID)
		cancel()
		if err != nil {
			return err
		}
		store.Exported = true
		if err := save(); err != nil {
			return err
		}
		slog.Info("exportação confirmada no Oracle", "loja", store.ID)
	}
	deliveryCtx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	if err := service.DeliverStore(deliveryCtx, w.Config, fmt.Sprintf("BAL%02d", store.ID), &store.Files, save); err != nil {
		return err
	}
	store.Done = true
	if err := save(); err != nil {
		return err
	}
	slog.Info("entrega concluída", "loja", store.ID)
	return nil
}

func (w Worker) readState() (state, error) {
	var s state
	data, err := os.ReadFile(w.StatePath)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, err
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return s, fmt.Errorf("ler checkpoint: %w", err)
	}
	return s, nil
}

// SweepSFTP collects external exports while preserving in-flight Oracle deliveries.
func (w Worker) SweepSFTP(ctx context.Context) error {
	s, err := w.readState()
	if err != nil {
		return err
	}
	pending := make(map[string]bool)
	for _, store := range s.Stores {
		if !store.Done {
			pending[fmt.Sprintf("BAL%02d", store.ID)] = true
		}
	}
	if s.Manual != nil && !s.Manual.Done {
		pending[fmt.Sprintf("BAL%02d", s.Manual.ID)] = true
	}
	ctx, cancel := context.WithTimeout(ctx, w.Timeout)
	defer cancel()
	stats, err := service.RunSyncCycleExcept(ctx, w.Config, func(folder string) bool {
		return pending[strings.ToUpper(folder)]
	})
	if err == nil && stats.Errors > 0 {
		return fmt.Errorf("varredura SFTP com %d erros", stats.Errors)
	}
	return err
}

func writeState(path string, s state) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".oracle-checkpoint-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := json.NewEncoder(f).Encode(s); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return durablefile.Rename(f.Name(), path)
}
