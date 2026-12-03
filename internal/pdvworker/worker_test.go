package pdvworker

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cslemes/balancas_consinco/internal/consinco"
)

func TestCycleContinuesAfterStoreFailure(t *testing.T) {
	w := Worker{StatePath: filepath.Join(t.TempDir(), "checkpoint.json")}
	initial := state{Checkpoint: 10, Limit: 20, Stores: []storeWork{{ID: 1}, {ID: 3}}}
	if err := writeState(w.StatePath, initial); err != nil {
		t.Fatal(err)
	}

	var attempted []int
	failure := errors.New("entrega indisponível")
	err := w.finishBatch(context.Background(), &initial, false, func(_ context.Context, store *storeWork) error {
		attempted = append(attempted, store.ID)
		if store.ID == 1 {
			return failure
		}
		store.Done = true
		return writeState(w.StatePath, initial)
	})
	if !errors.Is(err, failure) {
		t.Fatalf("erro = %v, esperado erro da loja", err)
	}
	if !reflect.DeepEqual(attempted, []int{1, 3}) {
		t.Fatalf("lojas tentadas = %v, esperado [1 3]", attempted)
	}
	got := readTestState(t, w.StatePath)
	if got.Checkpoint != 10 || got.Stores[0].Done || !got.Stores[1].Done {
		t.Fatalf("estado após falha parcial: %+v", got)
	}
}

func TestCycleAdvancesEmptyBatch(t *testing.T) {
	w := Worker{StatePath: filepath.Join(t.TempDir(), "checkpoint.json")}
	if err := writeState(w.StatePath, state{Checkpoint: 10, Limit: 20}); err != nil {
		t.Fatal(err)
	}
	if err := w.Cycle(context.Background(), 0, false); err != nil {
		t.Fatal(err)
	}
	got := readTestState(t, w.StatePath)
	if got.Checkpoint != 20 || got.Limit != 0 || len(got.Stores) != 0 {
		t.Fatalf("estado após lote vazio: %+v", got)
	}
}

func readTestState(t *testing.T, path string) state {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var got state
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	return got
}

var bootstrapDriverOnce sync.Once

type bootstrapDriver struct{}

func (bootstrapDriver) Open(string) (driver.Conn, error) { return bootstrapConn{}, nil }

type bootstrapConn struct{}

func (bootstrapConn) Prepare(q string) (driver.Stmt, error) { return bootstrapStmt{q: q}, nil }
func (bootstrapConn) Close() error                          { return nil }
func (bootstrapConn) Begin() (driver.Tx, error)             { return nil, errors.New("não deveria iniciar transação no bootstrap") }

type bootstrapStmt struct{ q string }

func (bootstrapStmt) Close() error  { return nil }
func (bootstrapStmt) NumInput() int { return -1 }
func (bootstrapStmt) Exec([]driver.Value) (driver.Result, error) {
	return nil, errors.New("não deveria executar escrita no bootstrap")
}
func (s bootstrapStmt) Query([]driver.Value) (driver.Rows, error) {
	if strings.Contains(strings.ToUpper(s.q), "TB_ULTCARGAPDV") {
		return &singleIntRow{val: 1466168}, nil
	}
	return nil, errors.New("não deveria consultar Changes() quando checkpoint == 0")
}

type singleIntRow struct {
	val  int64
	done bool
}

func (r *singleIntRow) Columns() []string { return []string{"NROCARGA"} }
func (r *singleIntRow) Close() error      { return nil }
func (r *singleIntRow) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func TestCycleInitializesZeroCheckpointWithoutExport(t *testing.T) {
	bootstrapDriverOnce.Do(func() {
		sql.Register("pdvworker_bootstrap_mock", bootstrapDriver{})
	})
	db, err := sql.Open("pdvworker_bootstrap_mock", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	statePath := filepath.Join(t.TempDir(), "oracle-checkpoint.json")
	w := Worker{
		Oracle:    consinco.Oracle{DB: db, User: "TESTE"},
		StatePath: statePath,
		Timeout:   5 * time.Second,
	}

	if err := w.Cycle(context.Background(), 0, false); err != nil {
		t.Fatalf("Cycle retornou erro inesperado no bootstrap: %v", err)
	}
	got := readTestState(t, statePath)
	if got.Checkpoint != 1466168 || got.Limit != 0 || len(got.Stores) != 0 {
		t.Fatalf("estado após bootstrap = %+v, esperado Checkpoint=1466168 sem lojas pendentes", got)
	}
}
