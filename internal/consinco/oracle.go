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
	var segment int
	if err := tx.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :emp`, store).Scan(&segment); err != nil {
		return fmt.Errorf("consultar segmento: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `BEGIN CONSINCO.PKG_MAD_ADMPRECO.SP_GERAPROMOCAO(:segmento, :emp, NULL, :usuario); END;`, segment, store, o.User); err != nil {
		return fmt.Errorf("gerar promoções: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `BEGIN CONSINCO.PKG_MAD_ADMPRECO.SP_VALIDAPRECO(:segmento, :emp, :usuario, 'T', 'N'); END;`, segment, store, o.User); err != nil {
		return fmt.Errorf("validar preços e exportar: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO CONSINCO.MRL_LOGEXPORTACAO
		(NROEMPRESA, SOFTPDV, DTAHOREXPORTACAO, USUEXPORTACAO, DTAMOVIMENTO, TIPOLOG, PARAM3, PARAM4)
		VALUES (:emp, 'TOLEDOPRIX4', SYSDATE, :usuario, TRUNC(SYSDATE), 'T',
			TO_CHAR(SYSDATE, 'DD-MON-YY'), TO_CHAR(SYSDATE, 'DD-MON-YY'))`, store, o.User); err != nil {
		return fmt.Errorf("registrar exportação: %w", err)
	}
	return tx.Commit()
}

func (o Oracle) Segment(ctx context.Context, store int) (int, error) {
	var segment int
	err := o.DB.QueryRowContext(ctx, `SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :emp`, store).Scan(&segment)
	return segment, err
}
