package consinco

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"sync"
	"testing"
)

var (
	mockDriverOnce sync.Once
	executedQueries []string
	queryMu         sync.Mutex
)

type mockDriver struct{}

func (d *mockDriver) Open(name string) (driver.Conn, error) {
	return &mockConn{}, nil
}

type mockConn struct{}

func (c *mockConn) Prepare(query string) (driver.Stmt, error) {
	return &mockStmt{query: query}, nil
}

func (c *mockConn) Close() error { return nil }

func (c *mockConn) Begin() (driver.Tx, error) {
	recordQuery("BEGIN TRANSACTION")
	return &mockTx{}, nil
}

type mockTx struct{}

func (t *mockTx) Commit() error {
	recordQuery("COMMIT")
	return nil
}

func (t *mockTx) Rollback() error {
	recordQuery("ROLLBACK")
	return nil
}

type mockStmt struct {
	query string
}

func (s *mockStmt) Close() error { return nil }

func (s *mockStmt) NumInput() int { return -1 }

func (s *mockStmt) Exec(args []driver.Value) (driver.Result, error) {
	recordQuery(s.query)
	return driver.RowsAffected(1), nil
}

func (s *mockStmt) Query(args []driver.Value) (driver.Rows, error) {
	recordQuery(s.query)
	upper := strings.ToUpper(s.query)

	if strings.Contains(upper, "MAX_EMPRESA") && strings.Contains(upper, "NROSEGMENTOPRINC") {
		return &singleValueRows{columns: []string{"NROSEGMENTOPRINC"}, value: int64(1)}, nil
	}
	if strings.Contains(upper, "MRL_EMPSOFTPDV") {
		if strings.Contains(upper, "DIRETEXPORTARQUIVO") {
			return &multiValueRows{
				columns: []string{"DIRETEXPORTARQUIVO", "SOFTPDV", "NOMEVIEW", "TIPOSOFT", "TIPOEXPORTACAO", "TIPODADOLINHA", "INDUSUARIOFTPBALANCA"},
				values:  []driver.Value{"BAL01", "TOLEDOPRIX4", "mrlx_cargabaltoledoprix4", "B", "S", "L", nil},
			}, nil
		}
		return &singleValueRows{columns: []string{"SOFTPDV"}, value: "TOLEDOPRIX4"}, nil
	}
	if strings.Contains(upper, "MAX_EMPRESASEG") {
		return &multiValueRows{
			columns: []string{"INDPRECOZEROBALANCA", "DIRETEXPORTARQUIVO", "TIPOEXPORTACAO"},
			values:  []driver.Value{"N", "BAL01", "C"},
		}, nil
	}
	if strings.Contains(upper, "MRL_LOGEXPORTACAO") && strings.Contains(upper, "MAX") {
		return &singleValueRows{columns: []string{"LAST_EXP"}, value: "26-NOV-26"}, nil
	}
	return &emptyRows{}, nil
}

func recordQuery(q string) {
	queryMu.Lock()
	defer queryMu.Unlock()
	executedQueries = append(executedQueries, q)
}

func getRecordedQueries() []string {
	queryMu.Lock()
	defer queryMu.Unlock()
	copied := make([]string, len(executedQueries))
	copy(copied, executedQueries)
	return copied
}

func resetRecordedQueries() {
	queryMu.Lock()
	defer queryMu.Unlock()
	executedQueries = nil
}

type singleValueRows struct {
	columns []string
	value   driver.Value
	read    bool
}

func (r *singleValueRows) Columns() []string { return r.columns }
func (r *singleValueRows) Close() error      { return nil }
func (r *singleValueRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.value
	return nil
}

type multiValueRows struct {
	columns []string
	values  []driver.Value
	read    bool
}

func (r *multiValueRows) Columns() []string { return r.columns }
func (r *multiValueRows) Close() error      { return nil }
func (r *multiValueRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	copy(dest, r.values)
	return nil
}

type emptyRows struct{}

func (r *emptyRows) Columns() []string            { return []string{} }
func (r *emptyRows) Close() error                 { return nil }
func (r *emptyRows) Next(dest []driver.Value) error { return io.EOF }

func initMockDB(t *testing.T) *sql.DB {
	t.Helper()
	mockDriverOnce.Do(func() {
		sql.Register("mock_oracle", &mockDriver{})
	})
	db, err := sql.Open("mock_oracle", "")
	if err != nil {
		t.Fatalf("falha ao abrir mock DB: %v", err)
	}
	return db
}

func TestOracleExportFlow(t *testing.T) {
	db := initMockDB(t)
	defer db.Close()

	resetRecordedQueries()

	oracle := Oracle{
		DB:   db,
		User: "TESTE",
	}

	err := oracle.Export(context.Background(), 1)
	if err != nil {
		t.Fatalf("Export retornou erro inesperado: %v", err)
	}

	queries := getRecordedQueries()

	// 1. Validar que SP_GERAPROMOCAO e SP_VALIDAPRECO não são chamadas (fluxo idêntico ao cargabalanca)
	for _, q := range queries {
		upper := strings.ToUpper(q)
		if strings.Contains(upper, "SP_GERAPROMOCAO") {
			t.Errorf("SP_GERAPROMOCAO não deveria ser chamada: %s", q)
		}
		if strings.Contains(upper, "SP_VALIDAPRECO") {
			t.Errorf("SP_VALIDAPRECO não deveria ser chamada: %s", q)
		}
		if strings.Contains(upper, "MAXX_SELECROWID") {
			t.Errorf("MAXX_SELECROWID não deveria ser chamada: %s", q)
		}
	}

	// 2. Validar que consultou MAX_EMPRESA, inseriu em MRL_LOGEXPORTACAO e deu COMMIT
	hasMaxEmpresa := false
	hasLogInsert := false
	hasCommit := false

	for _, q := range queries {
		upper := strings.ToUpper(q)
		if strings.Contains(upper, "MAX_EMPRESA") && strings.Contains(upper, "NROSEGMENTOPRINC") {
			hasMaxEmpresa = true
		}
		if strings.Contains(upper, "INSERT INTO CONSINCO.MRL_LOGEXPORTACAO") {
			hasLogInsert = true
		}
		if upper == "COMMIT" {
			hasCommit = true
		}
	}

	if !hasMaxEmpresa {
		t.Error("esperado consulta a MAX_EMPRESA para NROSEGMENTOPRINC")
	}
	if !hasLogInsert {
		t.Error("esperado INSERT INTO CONSINCO.MRL_LOGEXPORTACAO")
	}
	if !hasCommit {
		t.Error("esperado COMMIT da transação")
	}
}

func TestOracleSegment(t *testing.T) {
	db := initMockDB(t)
	defer db.Close()

	oracle := Oracle{DB: db, User: "TESTE"}
	seg, err := oracle.Segment(context.Background(), 1)
	if err != nil {
		t.Fatalf("Segment retornou erro inesperado: %v", err)
	}
	if seg != 1 {
		t.Errorf("Segment = %d, esperado 1", seg)
	}
}

func TestOracleChangesCoversCatalogAndPricing(t *testing.T) {
	db := initMockDB(t)
	defer db.Close()

	resetRecordedQueries()

	oracle := Oracle{DB: db, User: "TESTE"}
	if _, err := oracle.Changes(context.Background(), 100, 200); err != nil {
		t.Fatalf("Changes retornou erro inesperado: %v", err)
	}

	queries := getRecordedQueries()
	if len(queries) == 0 {
		t.Fatal("esperado ao menos uma query registrada")
	}
	upper := strings.ToUpper(queries[0])
	for _, tbl := range []string{
		"TB_PRODPRECO",
		"TB_PRODEMPRESA",
		"TB_PRODCODIGO",
		"TB_PRODUTO",
		"TB_PRODNUTRICIONAL",
		"MAP_PRODCODIGO",
	} {
		if !strings.Contains(upper, tbl) {
			t.Errorf("query Changes() deveria consultar %s", tbl)
		}
	}
}
