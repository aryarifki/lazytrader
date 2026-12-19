#!/usr/bin/env python3
"""Self-check for the ML validation harness. No framework, assert-based.

Run: /root/SMtracker/venv/bin/python3 tools/ml_validation/test_validate_ml.py
Exit 0 = all checks pass.
"""
import importlib.util
import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent
spec = importlib.util.spec_from_file_location("vm", HERE / "validate_ml.py")
vm = importlib.util.module_from_spec(spec)
spec.loader.exec_module(vm)


def check_gate_refuses_bad_model():
    gate, reasons = vm.decide_gate(mean_auc=0.53, std_auc=0.10, n_rows=514, n_dates=35)
    assert gate == "FAIL", gate
    assert any("ROC-AUC" in r for r in reasons), reasons
    assert any("std" in r for r in reasons), reasons
    assert any("signal dates" in r for r in reasons), reasons


def check_gate_promotes_good_model():
    gate, reasons = vm.decide_gate(mean_auc=0.61, std_auc=0.03, n_rows=1200, n_dates=180)
    assert gate == "PASS", (gate, reasons)
    assert reasons == [], reasons


def check_gate_refuses_missing_metrics():
    gate, reasons = vm.decide_gate(mean_auc=None, std_auc=None, n_rows=10, n_dates=2)
    assert gate == "FAIL"
    assert any("no fold" in r for r in reasons), reasons


def check_cost_model_is_positive_and_round_trip():
    assert vm.COMMISSION > 0 and vm.SLIPPAGE > 0
    assert abs(vm.FRICTION_ROUND_TRIP - 2 * (vm.COMMISSION + vm.SLIPPAGE)) < 1e-12


def check_tick_ladder_is_monotonic():
    sizes = [vm.tick_size(p) for p in (100, 300, 1000, 3000, 10000)]
    assert sizes == sorted(sizes), sizes
    assert sizes[0] < sizes[-1]


def check_ara_arb_brackets_price():
    for prev in (150.0, 1000.0, 8000.0):
        up, down = vm.ara_arb(prev)
        assert up > prev > down, (prev, up, down)


def check_dataset_hash_is_order_independent():
    import pandas as pd
    a = pd.DataFrame({"ticker": ["A", "B"], "signal_date": ["2026-01-01", "2026-01-02"], "x": [1, 2]})
    b = a.iloc[::-1].reset_index(drop=True)
    assert vm._dataset_hash(a) == vm._dataset_hash(b)


def check_dataset_hash_changes_with_values():
    import pandas as pd
    a = pd.DataFrame({"ticker": ["A"], "signal_date": ["2026-01-01"], "x": [1]})
    b = pd.DataFrame({"ticker": ["A"], "signal_date": ["2026-01-01"], "x": [2]})
    assert vm._dataset_hash(a) != vm._dataset_hash(b)


def main() -> int:
    checks = [v for k, v in sorted(globals().items()) if k.startswith("check_")]
    failures = []
    for fn in checks:
        try:
            fn()
            print(f"ok   {fn.__name__}")
        except AssertionError as exc:
            failures.append((fn.__name__, exc))
            print(f"FAIL {fn.__name__}: {exc}")
    print(f"\n{len(checks) - len(failures)}/{len(checks)} checks passed")
    return 0 if not failures else 1


if __name__ == "__main__":
    sys.exit(main())
