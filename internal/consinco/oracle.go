package consinco

import (
	"context"
	"database/sql"
	"fmt"
)

type StoreChange struct {
	Store    int
	Products int
	Load     int64
}

type Oracle struct {
	DB   *sql.DB
	User string
}

func (o Oracle) Latest(ctx context.Context, checkpoint int64) (int64, error) {
	var limit int64
	err := o.DB.QueryRowContext(ctx, `SELECT NVL(MAX(NROCARGA), :fallback)
		FROM CONSINCOMONITOR.TB_ULTCARGAPDV WHERE NROCARGA > :checkpoint`,
		checkpoint, checkpoint).Scan(&limit)
	return limit, err
}

func (o Oracle) Changes(ctx context.Context, checkpoint, limit int64) ([]StoreChange, error) {
	rows, err := o.DB.QueryContext(ctx, `SELECT p.NROEMPRESA, COUNT(DISTINCT p.SEQPRODUTO), MAX(p.NROCARGA)
		FROM CONSINCOMONITOR.TB_PRODPRECO p
		WHERE p.NROCARGA > :checkpoint AND p.NROCARGA <= :limite
		AND EXISTS (SELECT 1 FROM CONSINCO.MAP_PRODCODIGO c
			WHERE c.SEQPRODUTO = p.SEQPRODUTO AND c.TIPCODIGO = 'B')
		GROUP BY p.NROEMPRESA ORDER BY p.NROEMPRESA`, checkpoint, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var changes []StoreChange
	for rows.Next() {
		var change StoreChange
		if err := rows.Scan(&change.Store, &change.Products, &change.Load); err != nil {
			return nil, err
		}
		changes = append(changes, change)
	}
	return changes, rows.Err()
}

func (o Oracle) Export(ctx context.Context, store int) error {
	tx, err := o.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// 1. Obter segmento da loja
	var segment int
	if err := tx.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :emp`, store).Scan(&segment); err != nil {
		return fmt.Errorf("consultar segmento: %w", err)
	}

	// 2. Validar preços e gerar carga no Oracle (reproduz frmCargaSoftIntegracao: SP_VALIDAPRECO)
	if _, err := tx.ExecContext(ctx, `BEGIN CONSINCO.PKG_MAD_ADMPRECO.SP_VALIDAPRECO(:segmento, :emp, :usuario, 'T', 'N'); END;`, segment, store, o.User); err != nil {
		return fmt.Errorf("validar preços e exportar: %w", err)
	}

	// 3. Consultar SOFTPDV da empresa (MRL_EMPSOFTPDV)
	softPDV := "TOLEDOPRIX4"
	var queriedSoftPDV string
	err = tx.QueryRowContext(ctx, `SELECT A.SOFTPDV
		FROM CONSINCO.MRL_EMPSOFTPDV A
		WHERE A.NROEMPRESA = :emp
		AND NVL(A.STATUS, 'A') = 'A'
		AND NVL(A.TIPOSOFT, 'P') IN ('V', 'B', 'A')
		AND A.SOFTPDV != 'ACRUX-PDV'
		ORDER BY DECODE(A.TIPOSOFT, 'P', 0, 1)`, store).Scan(&queriedSoftPDV)
	if err == nil && queriedSoftPDV != "" {
		softPDV = queriedSoftPDV
	}

	// 3b. Obter detalhes adicionais do SOFTPDV (diretório de exportação / view)
	var exportDir, viewName, tipoSoft, tipoExportacao, tipoDadoLinha, indUsuarioFTP sql.NullString
	_ = tx.QueryRowContext(ctx, `SELECT A.DIRETEXPORTARQUIVO, A.SOFTPDV,
			A.NOMEVIEW, A.TIPOSOFT, 
			A.TIPOEXPORTACAO, A.TIPODADOLINHA,
			A.INDUSUARIOFTPBALANCA
		FROM CONSINCO.MRL_EMPSOFTPDV A
		WHERE NVL(A.STATUS, 'A') = 'A'
		AND A.NROEMPRESA = :emp
		AND A.SOFTPDV = :softpdv`, store, softPDV).Scan(
		&exportDir, &queriedSoftPDV, &viewName, &tipoSoft, &tipoExportacao, &tipoDadoLinha, &indUsuarioFTP,
	)

	// 4. Consultar parâmetros balança da empresa/segmento (MAX_EMPRESASEG)
	var indPrecoZero, diretExportSeg, tipoExportSeg sql.NullString
	_ = tx.QueryRowContext(ctx, `SELECT NVL(A.INDPRECOZEROBALANCA, 'N'),
			A.DIRETEXPORTARQUIVO,
			NVL(A.TIPOEXPORTACAO, 'C')
		FROM CONSINCO.MAX_EMPRESASEG A
		WHERE A.NROEMPRESA = :emp 
		AND A.NROSEGMENTO = :segmento`, store, segment).Scan(
		&indPrecoZero, &diretExportSeg, &tipoExportSeg,
	)

	// 5. Consultar última exportação registrada (PARAM4)
	var lastExp string
	err = tx.QueryRowContext(ctx, `SELECT NVL(TO_CHAR(MAX(A.DTAHOREXPORTACAO), 'DD-MON-YY'), TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY'))
		FROM CONSINCO.MRL_LOGEXPORTACAO A 
		WHERE A.NROEMPRESA = :emp
		AND A.SOFTPDV = :softpdv
		AND A.TIPOLOG IN ('P', 'T')`, store, softPDV).Scan(&lastExp)
	if err != nil || lastExp == "" {
		_ = tx.QueryRowContext(ctx, `SELECT TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY') FROM DUAL`).Scan(&lastExp)
	}

	// 6. Registrar histórico oficial de exportação (MRL_LOGEXPORTACAO)
	if _, err := tx.ExecContext(ctx, `INSERT INTO CONSINCO.MRL_LOGEXPORTACAO (
			NROEMPRESA, SOFTPDV,
			DTAHOREXPORTACAO, USUEXPORTACAO,
			TIPOLOG, PARAM1,
			PARAM2, PARAM3, PARAM4,
			PARAM5,
			DTAMOVIMENTO
		) VALUES (
			:emp, :softpdv,
			SYSDATE, :usuario,
			'T', NULL,
			NULL,
			TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY'),
			:lastExp,
			DECODE(:softpdv, 'EMPORIUM', 'E', NULL),
			DECODE(:softpdv || 'Total', 'EMPORIUMTotal', TO_DATE('01-jan-1990', 'DD-mon-YYYY'), NULL)
		)`, store, softPDV, o.User, lastExp); err != nil {
		return fmt.Errorf("registrar exportação: %w", err)
	}

	// 7. Limpeza de seleções temporárias (MAXX_SELECROWID)
	_, _ = tx.ExecContext(ctx, `DELETE FROM CONSINCO.MAXX_SELECROWID A WHERE A.STRING1 = 'S'`)
	_, _ = tx.ExecContext(ctx, `DELETE FROM CONSINCO.MAXX_SELECROWID A WHERE A.STRING1 = 'P'`)

	// 8. Commit
	return tx.Commit()
}

func (o Oracle) Segment(ctx context.Context, store int) (int, error) {
	var segment int
	err := o.DB.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :emp`, store).Scan(&segment)
	return segment, err
}
