#!/usr/bin/env python3
"""
tools/evaluate_shadow_models.py
Champion vs Challenger Evaluation & Promotion Framework (POIN 4 & POIN 11/12).
Evaluates Shadow AI Model inferences against Baseline Rule-Only actual performance.
"""

from __future__ import annotations

import argparse
import json
import logging
import sys
from datetime import date, datetime, timedelta
from pathlib import Path
from typing import Any

import numpy as np
import pandas as pd
import psycopg2
from psycopg2.extras import RealDictCursor

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT))
sys.path.insert(0, str(ROOT / "src"))

logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(levelname)s] %(message)s")
logger = logging.getLogger("evaluate_shadow_models")

DB_URL = "postgresql://adryan:adryan@localhost:5432/bandarmology"
DEFAULT_FRICTION_PCT = 0.60  # 0.40% commission + 0.20% slippage


def load_shadow_evaluation_dataset(conn, days: int = 60) -> pd.DataFrame:
    """
    Loads closed signals joined with actual outcomes and shadow AI inferences.
    """
    cutoff_date = date.today() - timedelta(days=days)
    query = """
        SELECT 
            s.id,
            s.ticker,
            s.signal_date,
            s.entry_price,
            s.status as signal_status,
            s.features_snapshot,
            o.realized_pnl_pct,
            o.days_held,
            l.label_barrier,
            l.touch_type
        FROM public.signals s
        LEFT JOIN public.signal_outcomes o ON s.id = o.id
        LEFT JOIN public.ml_labels l ON s.id = l.signal_id
        WHERE s.signal_date >= %s
        ORDER BY s.signal_date ASC, s.id ASC;
    """
    with conn.cursor(cursor_factory=RealDictCursor) as cur:
        cur.execute(query, (cutoff_date,))
        rows = cur.fetchall()

    if not rows:
        return pd.DataFrame()

    records = []
    for r in rows:
        feat_raw = r["features_snapshot"]
        feat = json.loads(feat_raw) if isinstance(feat_raw, str) else (feat_raw or {})

        pnl = r["realized_pnl_pct"]
        if pnl is None and r["touch_type"] == "UPPER":
            pnl = 8.90
        elif pnl is None and r["touch_type"] == "LOWER":
            pnl = -8.90
        elif pnl is None and r["label_barrier"] == 1:
            pnl = 5.0
        elif pnl is None and r["label_barrier"] == -1:
            pnl = -5.0

        ai_prob = feat.get("ai_prob_win") or (feat.get("ml_win_prob", 0.0) / 100.0 if feat.get("ml_win_prob") else None)
        ai_approved = feat.get("ai_shadow_approved")
        if ai_approved is None and ai_prob is not None:
            ai_approved = bool(ai_prob >= 0.50)

        records.append({
            "signal_id": r["id"],
            "ticker": r["ticker"],
            "signal_date": r["signal_date"],
            "entry_price": float(r["entry_price"] or 0.0),
            "realized_pnl": float(pnl) if pnl is not None else None,
            "label_barrier": r["label_barrier"],
            "touch_type": r["touch_type"],
            "ai_prob_win": float(ai_prob) if ai_prob is not None else None,
            "ai_approved": ai_approved,
            "ai_label": feat.get("ai_label", "UNRATED"),
        })

    return pd.DataFrame(records)


def compute_metrics(df: pd.DataFrame, friction: float = DEFAULT_FRICTION_PCT) -> dict[str, Any]:
    if df.empty:
        return {"n": 0, "win_rate": 0.0, "expectancy_net": 0.0, "avg_pnl": 0.0, "profit_factor": 0.0}

    closed = df[df["realized_pnl"].notna()].copy()
    if closed.empty:
        return {"n": 0, "win_rate": 0.0, "expectancy_net": 0.0, "avg_pnl": 0.0, "profit_factor": 0.0}

    pnl = closed["realized_pnl"].to_numpy()
    wins = pnl > 0
    losses = pnl < 0

    win_rate = float(np.mean(wins) * 100.0) if len(pnl) > 0 else 0.0
    avg_pnl = float(np.mean(pnl)) if len(pnl) > 0 else 0.0
    expectancy = avg_pnl - friction

    total_gains = float(np.sum(pnl[wins])) if np.any(wins) else 0.0
    total_losses = float(abs(np.sum(pnl[losses]))) if np.any(losses) else 0.0
    profit_factor = round(total_gains / total_losses, 2) if total_losses > 0 else 99.0

    return {
        "n": len(closed),
        "win_rate": round(win_rate, 2),
        "avg_pnl": round(avg_pnl, 2),
        "expectancy_net": round(expectancy, 2),
        "profit_factor": profit_factor,
        "total_wins": int(np.sum(wins)),
        "total_losses": int(np.sum(losses)),
    }


def evaluate_champion_challenger(days: int = 60, promote: bool = False, db_url: str = DB_URL) -> dict[str, Any]:
    conn = psycopg2.connect(db_url)
    try:
        df = load_shadow_evaluation_dataset(conn, days=days)
        if df.empty:
            logger.warning("Tidak ada data sinyal dalam jendela evaluasi shadow.")
            return {"status": "NO_DATA"}

        rule_only = compute_metrics(df)

        ai_evaluated = df[df["ai_prob_win"].notna()]
        challenger_approved = df[df["ai_approved"] == True]
        challenger_rejected = df[df["ai_approved"] == False]

        approved_metrics = compute_metrics(challenger_approved)
        rejected_metrics = compute_metrics(challenger_rejected)

        avoided_losses = int(np.sum(challenger_rejected["realized_pnl"] < 0)) if not challenger_rejected.empty else 0
        missed_wins = int(np.sum(challenger_rejected["realized_pnl"] > 0)) if not challenger_rejected.empty else 0

        edge = approved_metrics["expectancy_net"] - rule_only["expectancy_net"] if approved_metrics["n"] > 0 else 0.0
        wr_delta = approved_metrics["win_rate"] - rule_only["win_rate"] if approved_metrics["n"] > 0 else 0.0

        is_better = bool(
            approved_metrics["n"] >= 15
            and edge > 0.50
            and wr_delta > 3.0
            and approved_metrics["expectancy_net"] > 0.0
        )

        logger.info("====================================================================")
        logger.info("🏆 EVALUASI CHAMPION (RULE-ONLY) VS CHALLENGER (AI SHADOW)")
        logger.info("====================================================================")
        logger.info(f"Jendela Evaluasi    : {days} hari terakhir")
        logger.info(f"Total Sinyal Selesai: {rule_only['n']} trades")
        logger.info("--------------------------------------------------------------------")
        logger.info(f"👑 Champion (Rule)   : WR={rule_only['win_rate']}% | Exp={rule_only['expectancy_net']:+.2f}% | PF={rule_only['profit_factor']}")
        logger.info(f"🤖 Challenger (AI App): WR={approved_metrics['win_rate']}% | Exp={approved_metrics['expectancy_net']:+.2f}% | PF={approved_metrics['profit_factor']} (N={approved_metrics['n']})")
        logger.info(f"⛔ AI Rejected Trades: WR={rejected_metrics['win_rate']}% | Exp={rejected_metrics['expectancy_net']:+.2f}% (N={rejected_metrics['n']})")
        logger.info("--------------------------------------------------------------------")
        logger.info(f"🛡️ Kerugian Dicegah : {avoided_losses} sinyal LOSS berhasil disaring")
        logger.info(f"⚠️ Potensi Terlewat : {missed_wins} sinyal WIN terbuang")
        logger.info(f"📈 Net Edge Model    : {edge:+.2f}% net expectancy delta ({wr_delta:+.2f}% WR delta)")
        logger.info("====================================================================")

        verdict = "PASS" if is_better else "HOLD"
        logger.info(f"Status Promosi: {verdict} (Kriteria promosi: N>=15, Net Edge > +0.50%, Net Exp > 0)")

        if promote:
            if is_better:
                with conn.cursor() as cur:
                    # Promosikan model challenger terbaru yang berstatus PASS
                    cur.execute("""
                        UPDATE public.ml_model_registry
                        SET is_active = FALSE
                        WHERE is_active = TRUE;

                        UPDATE public.ml_model_registry
                        SET is_active = TRUE, updated_at = CURRENT_TIMESTAMP
                        WHERE version = (
                            SELECT version FROM public.ml_model_registry
                            ORDER BY trained_at DESC LIMIT 1
                        );
                    """)
                conn.commit()
                logger.info("✅ Model Challenger berhasil dipromosikan menjadi ACTIVE di ml_model_registry!")
            else:
                logger.warning("❌ Model Challenger belum memenuhi kriteria promosi. Promosi dibatalkan.")

        return {
            "status": verdict,
            "champion_rule": rule_only,
            "challenger_ai": approved_metrics,
            "rejections": rejected_metrics,
            "avoided_losses": avoided_losses,
            "missed_wins": missed_wins,
            "net_edge_pct": round(edge, 2),
            "win_rate_delta_pct": round(wr_delta, 2)
        }
    finally:
        conn.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Evaluate Champion vs Challenger ML Models")
    parser.add_argument("--days", type=int, default=60, help="Jendela hari evaluasi")
    parser.add_argument("--promote", action="store_true", help="Promosikan challenger jika mengalahkan champion")
    parser.add_argument("--json", action="store_true", help="Output JSON format")
    args = parser.parse_args()

    res = evaluate_champion_challenger(days=args.days, promote=args.promote)
    if args.json:
        print(json.dumps(res, indent=2))
