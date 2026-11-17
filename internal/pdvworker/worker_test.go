package pdvworker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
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
