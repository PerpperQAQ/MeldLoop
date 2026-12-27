import unittest

from lfp10_billing import reconcile


class BillingTest(unittest.TestCase):
    def setUp(self):
        self.usage = {"requests": [dict(provider_request=k, project="booking", connection="local-test",
                                       tokens=10, issues=["api", "web"]) for k in ("a", "b", "c")]}

    @staticmethod
    def charge(request, amount, unit="CNY", tokens="10"):
        return dict(provider_request=request, actual_amount=amount, currency=unit, tokens=tokens)

    def test_same_request_used_by_two_tasks_counted_once(self):
        result = reconcile(self.usage, [self.charge("a", "0.010001"), self.charge("b", "0.02"),
                                        self.charge("c", "0.00", "USD"), self.charge("other", "10")])
        self.assertEqual(result["total_tokens"], 30)
        self.assertEqual(result["matched_totals"], {"CNY": "0.030001", "USD": "0.00"})
        self.assertEqual(result["status"], "reconciled")
        self.assertEqual(result["statement_rows_outside_scope"], 1)

    def test_unknown_and_disputed_amounts_excluded(self):
        result = reconcile(self.usage, [self.charge("a", "0.00"), self.charge("b", "0.55", tokens="11")])
        self.assertEqual(result["status"], "incomplete")
        self.assertEqual([row["status"] for row in result["requests"]], ["matched", "token_mismatch", "pending"])
        self.assertEqual([row["actual_amount"] for row in result["requests"]], ["0.00", None, None])

    def test_ambiguous_rows_and_invalid_money_rejected(self):
        row = self.charge("a", "0.44")
        for rows in ([row, row], [dict(row, actual_amount="NaN")], [dict(row, currency="")],
                     [dict(row, provider_request="")]):
            with self.subTest(rows=rows), self.assertRaises(ValueError):
                reconcile(self.usage, rows)
        self.usage["requests"].append(self.usage["requests"][0])
        with self.assertRaises(ValueError):
            reconcile(self.usage)
