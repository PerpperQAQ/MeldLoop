"""Match a scoped usage export against normalized request-level supplier charges, offline."""
import argparse
import csv
from decimal import Decimal, localcontext
import json
from pathlib import Path
import re


def reconcile(usage, statement=None):
    requests = {}
    for row in usage["requests"]:
        request = row["provider_request"]
        if not isinstance(request, str) or not request or request in requests:
            raise ValueError("Expected one usage receipt per provider request")
        tokens = row["tokens"]
        if type(tokens) is not int or tokens < 0:
            raise ValueError("Invalid receipt token count")
        requests[request] = dict(provider_request=request, project=row["project"],
                                 connection=row["connection"], tokens=tokens, status="pending",
                                 actual_amount=None, currency=None)
    if not requests:
        raise ValueError("Usage export contains no requests")

    matched = set()
    outside_scope = 0
    totals = {}
    for row in statement or ():
        if None in row or not isinstance(row.get("provider_request"), str) or not row["provider_request"].strip():
            raise ValueError("Malformed statement line or missing request ID")
        request = row["provider_request"]
        if request not in requests:
            outside_scope += 1
            continue
        if request in matched:
            raise ValueError("Multiple statement lines for the same request")
        matched.add(request)
        currency = row["currency"]
        value = row["actual_amount"]
        if not re.fullmatch(r"[A-Z]{3}", currency or "") or not re.fullmatch(r"[0-9]{1,20}(?:\.[0-9]{1,18})?", value or ""):
            raise ValueError("Expected a currency code and a non-negative decimal charge")
        item = requests[request]
        supplier_tokens = row.get("tokens")
        if supplier_tokens and (not supplier_tokens.isascii() or not supplier_tokens.isdecimal()):
            raise ValueError("Invalid statement token count")
        if supplier_tokens and int(supplier_tokens) != item["tokens"]:
            item.update(status="token_mismatch", statement_tokens=int(supplier_tokens))
            continue
        amount = Decimal(value)
        with localcontext() as ctx:
            ctx.prec = 40 + len(str(len(requests)))
            totals[currency] = totals.get(currency, Decimal(0)) + amount
        item.update(status="matched", actual_amount=value, currency=currency)
    complete = all(item["status"] == "matched" for item in requests.values())
    return dict(status="reconciled" if complete else "incomplete", requests=list(requests.values()),
                total_tokens=sum(item["tokens"] for item in requests.values()),
                matched_totals={unit: format(amount, "f") for unit, amount in totals.items()},
                statement_rows_outside_scope=outside_scope)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("usage", type=Path, help="historical-usage.json or an equivalent scoped export")
    parser.add_argument("--statement", type=Path, help="UTF-8 CSV with provider_request, currency, actual_amount and optional tokens")
    args = parser.parse_args()
    try:
        usage = json.loads(args.usage.read_bytes())
        if args.statement:
            with args.statement.open(encoding="utf-8-sig", newline="") as file:
                rows = csv.DictReader(file, strict=True)
                fields = rows.fieldnames or []
                if len(set(fields)) != len(fields) or not {"provider_request", "currency", "actual_amount"} <= set(fields):
                    raise ValueError("Expected provider_request, currency and actual_amount CSV columns")
                result = reconcile(usage, rows)
        else:
            result = reconcile(usage)
    except (KeyError, TypeError, OSError, ValueError, csv.Error) as error:
        parser.exit(1, f"Invalid input: {error}\n")
    print(json.dumps(result, indent=2))
    return 0 if result["status"] == "reconciled" else 2


if __name__ == "__main__":
    raise SystemExit(main())
