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
	err := o.DB.QueryRowContext(ctx, `SELECT NVL(MAX(NROCARGA), :1)
		FROM CONSINCOMONITOR.TB_ULTCARGAPDV WHERE NROCARGA > :2`,
		checkpoint, checkpoint).Scan(&limit)
	return limit, err
}

func (o Oracle) Changes(ctx context.Context, checkpoint, limit int64) ([]StoreChange, error) {
	rows, err := o.DB.QueryContext(ctx, `WITH eventos AS (
			SELECT p.NROEMPRESA, p.SEQPRODUTO, p.NROCARGA
			  FROM CONSINCOMONITOR.TB_PRODPRECO p
			 WHERE p.NROCARGA > :1 AND p.NROCARGA <= :2
			UNION ALL
			SELECT e.NROEMPRESA, e.SEQPRODUTO, e.NROCARGA
			  FROM CONSINCOMONITOR.TB_PRODEMPRESA e
			 WHERE e.NROCARGA > :3 AND e.NROCARGA <= :4
			UNION ALL
			SELECT c.NROEMPRESA, c.SEQPRODUTO, c.NROCARGA
			  FROM CONSINCOMONITOR.TB_PRODCODIGO c
			 WHERE c.NROCARGA > :5 AND c.NROCARGA <= :6
			UNION ALL
			SELECT s.NROEMPRESA, pr.SEQPRODUTO, pr.NROCARGA
			  FROM CONSINCOMONITOR.TB_PRODUTO pr
			  JOIN CONSINCO.MRL_PRODEMPSEG s
			    ON s.SEQPRODUTO = pr.SEQPRODUTO AND s.STATUSVENDA = 'A'
			 WHERE pr.NROCARGA > :7 AND pr.NROCARGA <= :8
			UNION ALL
			SELECT s.NROEMPRESA, n.SEQPRODUTO, n.NROCARGA
			  FROM CONSINCOMONITOR.TB_PRODNUTRICIONAL n
			  JOIN CONSINCO.MRL_PRODEMPSEG s
			    ON s.SEQPRODUTO = n.SEQPRODUTO AND s.STATUSVENDA = 'A'
			 WHERE n.NROCARGA > :9 AND n.NROCARGA <= :10
		)
		SELECT ev.NROEMPRESA, COUNT(DISTINCT ev.SEQPRODUTO), MAX(ev.NROCARGA)
		  FROM eventos ev
		 WHERE EXISTS (
		     SELECT 1 FROM CONSINCO.MAP_PRODCODIGO c
		      WHERE c.SEQPRODUTO = ev.SEQPRODUTO AND c.TIPCODIGO = 'B'
		 )
		 GROUP BY ev.NROEMPRESA
		 ORDER BY ev.NROEMPRESA`,
		checkpoint, limit,
		checkpoint, limit,
		checkpoint, limit,
		checkpoint, limit,
		checkpoint, limit,
	)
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

	// 1. Validar existência da loja em MAX_EMPRESA (mesmo fluxo do cargabalanca)
	var segment int
	if err := tx.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :1`, store).Scan(&segment); err != nil {
		return fmt.Errorf("consultar segmento: %w", err)
	}

	// 2. Registrar solicitação de carga oficial em MRL_LOGEXPORTACAO (mesmo fluxo do cargabalanca)
	if _, err := tx.ExecContext(ctx, `INSERT INTO CONSINCO.MRL_LOGEXPORTACAO (
			NROEMPRESA, SOFTPDV, DTAHOREXPORTACAO, USUEXPORTACAO, TIPOLOG, PARAM3, PARAM4
		)
		SELECT :1, 'TOLEDOPRIX4', SYSDATE, :2, 'T',
		       TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY', 'NLS_DATE_LANGUAGE=AMERICAN'),
		       NVL(
		           TO_CHAR(MAX(DTAHOREXPORTACAO), 'DD-MON-YY', 'NLS_DATE_LANGUAGE=AMERICAN'),
		           TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY', 'NLS_DATE_LANGUAGE=AMERICAN')
		       )
		  FROM CONSINCO.MRL_LOGEXPORTACAO
		 WHERE NROEMPRESA = :3 AND SOFTPDV = 'TOLEDOPRIX4' AND TIPOLOG IN ('P', 'T')`,
		store, o.User, store); err != nil {
		return fmt.Errorf("registrar exportação: %w", err)
	}

	return tx.Commit()
}

func (o Oracle) Segment(ctx context.Context, store int) (int, error) {
	var segment int
	err := o.DB.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :1`, store).Scan(&segment)
	return segment, err
}
