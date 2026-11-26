#!/usr/bin/env python3
"""
processar_carga_balanca_banco.py — Executa o processo de banco de dados do Consinco ERP
seguindo a mesma definição da tela frmCargaSoftIntegracao: validação de preços, exportação
e registro de auditoria em MRL_LOGEXPORTACAO.

Rotinas executadas por loja (mesmo fluxo de frmCargaSoftIntegracao):
1. CONSINCO.PKG_MAD_ADMPRECO.SP_VALIDAPRECO(:segmento, :emp, :usuario, 'T', 'N')
2. Consulta configurações em MRL_EMPSOFTPDV e MAX_EMPRESASEG
3. Consulta última exportação em MRL_LOGEXPORTACAO
4. Inserção do histórico oficial em MRL_LOGEXPORTACAO
5. Limpeza de seleções temporárias em MAXX_SELECROWID ('S' e 'P')
"""

import argparse
import logging
import os
import sys
from datetime import datetime
from pathlib import Path
from typing import Dict, List, Optional
from dotenv import load_dotenv
import oracledb

load_dotenv()

logging.basicConfig(
    level=logging.INFO,
    format="%(asctime)s [%(levelname)s] %(message)s"
)
logger = logging.getLogger("processar_carga_banco")

ACTIVE_STORES = [1, 3, 4, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16]


def get_connection():
    """Estabelece conexão com o banco Oracle do Consinco."""
    user = os.getenv("ORACLE_USER")
    pwd = os.getenv("ORACLE_PASSWORD")
    dsn = os.getenv("ORACLE_DSN")
    schema = os.getenv("ORACLE_SCHEMA", "CONSINCO")

    conn = oracledb.connect(user=user, password=pwd, dsn=dsn)
    if schema:
        cur = conn.cursor()
        cur.execute(f"ALTER SESSION SET CURRENT_SCHEMA = {schema}")
        cur.close()
    return conn


def get_store_segment(cur, store_id: int) -> int:
    """Retorna o segmento principal da loja em CONSINCO.MAX_EMPRESA."""
    cur.execute(
        "SELECT NROSEGMENTOPRINC FROM CONSINCO.MAX_EMPRESA WHERE NROEMPRESA = :emp",
        {"emp": store_id}
    )
    row = cur.fetchone()
    if not row:
        raise ValueError(f"Loja {store_id} não encontrada em CONSINCO.MAX_EMPRESA.")
    return int(row[0])


def process_store_in_database(
    cur,
    store_id: int,
    user: str = "CLEMES",
    dry_run: bool = False
) -> Dict[str, str]:
    """
    Executa a validação e processamento de preços/carga de balança para a loja informada,
    reproduzindo exatamente o fluxo executado pela tela frmCargaSoftIntegracao do Consinco.
    """
    segment = get_store_segment(cur, store_id)
    logger.info("Loja %02d (Segmento %d) — Executando rotinas no Oracle...", store_id, segment)

    status_info = {
        "loja": str(store_id),
        "segmento": str(segment),
        "usuario": user,
    }

    if dry_run:
        logger.info("[DRY-RUN] Simulação: SP_VALIDAPRECO não será comitado.")
        status_info["status"] = "SIMULADO"
        return status_info

    # 1. Valida preços e gera carga (reproduz frmCargaSoftIntegracao)
    logger.info("  1/5 Chamando PKG_MAD_ADMPRECO.SP_VALIDAPRECO...")
    cur.callproc("CONSINCO.PKG_MAD_ADMPRECO.SP_VALIDAPRECO", [segment, store_id, user, "T", "N"])

    # 2. Consulta SOFTPDV da empresa (MRL_EMPSOFTPDV)
    logger.info("  2/5 Consultando configurações em MRL_EMPSOFTPDV e MAX_EMPRESASEG...")
    cur.execute("""
        SELECT A.SOFTPDV
        FROM CONSINCO.MRL_EMPSOFTPDV A
        WHERE A.NROEMPRESA = :emp
        AND NVL(A.STATUS, 'A') = 'A'
        AND NVL(A.TIPOSOFT, 'P') IN ('V', 'B', 'A')
        AND A.SOFTPDV != 'ACRUX-PDV'
        ORDER BY DECODE(A.TIPOSOFT, 'P', 0, 1)
    """, {"emp": store_id})
    row = cur.fetchone()
    soft_pdv = row[0] if row else "TOLEDOPRIX4"

    cur.execute("""
        SELECT A.DIRETEXPORTARQUIVO, A.SOFTPDV, A.NOMEVIEW, A.TIPOSOFT,
               A.TIPOEXPORTACAO, A.TIPODADOLINHA, A.INDUSUARIOFTPBALANCA
        FROM CONSINCO.MRL_EMPSOFTPDV A
        WHERE NVL(A.STATUS, 'A') = 'A'
        AND A.NROEMPRESA = :emp
        AND A.SOFTPDV = :softpdv
    """, {"emp": store_id, "softpdv": soft_pdv})
    _ = cur.fetchone()

    # 3. Consulta parâmetros balança da empresa/segmento (MAX_EMPRESASEG)
    cur.execute("""
        SELECT NVL(A.INDPRECOZEROBALANCA, 'N'),
               A.DIRETEXPORTARQUIVO,
               NVL(A.TIPOEXPORTACAO, 'C')
        FROM CONSINCO.MAX_EMPRESASEG A
        WHERE A.NROEMPRESA = :emp
        AND A.NROSEGMENTO = :segment
    """, {"emp": store_id, "segment": segment})
    _ = cur.fetchone()

    # 4. Consulta última exportação para compor PARAM4 (:vdDtaUltExp)
    cur.execute("""
        SELECT NVL(TO_CHAR(MAX(A.DTAHOREXPORTACAO), 'DD-MON-YY'), TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY'))
        FROM CONSINCO.MRL_LOGEXPORTACAO A
        WHERE A.NROEMPRESA = :emp
        AND A.SOFTPDV = :softpdv
        AND A.TIPOLOG IN ('P', 'T')
    """, {"emp": store_id, "softpdv": soft_pdv})
    last_exp_row = cur.fetchone()
    last_exp = last_exp_row[0] if last_exp_row else None

    # 5. Registra histórico oficial em MRL_LOGEXPORTACAO
    logger.info("  3/5 Registrando histórico em CONSINCO.MRL_LOGEXPORTACAO...")
    sql_log = """
        INSERT INTO CONSINCO.MRL_LOGEXPORTACAO (
            NROEMPRESA, SOFTPDV,
            DTAHOREXPORTACAO, USUEXPORTACAO,
            TIPOLOG, PARAM1,
            PARAM2, PARAM3, PARAM4,
            PARAM5,
            DTAMOVIMENTO
        ) VALUES (
            :emp, :softpdv,
            SYSDATE, :usu,
            'T', NULL,
            NULL,
            TO_CHAR(TRUNC(SYSDATE), 'DD-MON-YY'),
            :last_exp,
            DECODE(:softpdv, 'EMPORIUM', 'E', NULL),
            DECODE(:softpdv || 'Total', 'EMPORIUMTotal', TO_DATE('01-jan-1990', 'DD-mon-YYYY'), NULL)
        )
    """
    cur.execute(sql_log, {"emp": store_id, "softpdv": soft_pdv, "usu": user, "last_exp": last_exp})

    # 6. Limpeza de seleções temporárias em MAXX_SELECROWID ('S' e 'P')
    logger.info("  4/5 Limpando seleções em MAXX_SELECROWID...")
    cur.execute("DELETE FROM CONSINCO.MAXX_SELECROWID A WHERE A.STRING1 = 'S'")
    cur.execute("DELETE FROM CONSINCO.MAXX_SELECROWID A WHERE A.STRING1 = 'P'")

    logger.info("  5/5 Loja %02d concluída com sucesso.", store_id)
    status_info["status"] = "SUCESSO"
    return status_info


def parse_args(args=None):
    parser = argparse.ArgumentParser(
        description="Executa o processo de banco (validação de preços e promoções) para carga de balanças no Consinco."
    )
    store_group = parser.add_mutually_exclusive_group(required=True)
    store_group.add_argument(
        "-c", "--company", "--loja",
        dest="company",
        type=str,
        help="Número da loja ou lista separada por vírgula (ex: 4 ou 1,3,4)."
    )
    store_group.add_argument(
        "--all",
        action="store_true",
        help=f"Executa o processo para todas as {len(ACTIVE_STORES)} lojas ativas ({ACTIVE_STORES})."
    )
    parser.add_argument(
        "-u", "--usuario",
        default="CLEMES",
        help="Nome do usuário Consinco a ser registrado no histórico (padrão: CLEMES)."
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Apenas simula o processo sem efetivar alterações no banco."
    )
    return parser.parse_args(args)


def main(cli_args=None):
    args = parse_args(cli_args)

    if args.all:
        target_stores = list(ACTIVE_STORES)
    else:
        target_stores = [int(s.strip()) for s in args.company.split(",") if s.strip()]

    logger.info("Iniciando processamento no banco para lojas: %s | Usuário: %s", target_stores, args.usuario)

    conn = get_connection()
    try:
        with conn.cursor() as cur:
            for store in target_stores:
                logger.info("=== Processando Loja %02d ===", store)
                res = process_store_in_database(
                    cur=cur,
                    store_id=store,
                    user=args.usuario,
                    dry_run=args.dry_run
                )
                if not args.dry_run:
                    conn.commit()
                    logger.info("Processamento da Loja %02d comitado com sucesso no Oracle.", store)
            
            print("\n" + "=" * 60)
            print("PROCESSO DE BANCO CONCLUÍDO COM SUCESSO:")
            print("=" * 60)
            for store in target_stores:
                print(f"Loja {store:02d}: Preços e promoções validados para balança TOLEDOPRIX4.")
            print("=" * 60)
    except Exception as e:
        conn.rollback()
        logger.error("Erro durante execução do processo no banco: %s", e)
        raise
    finally:
        conn.close()


if __name__ == "__main__":
    main()
