import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "src"))
from totals import total_cents


class Totals(unittest.TestCase):
    def test_empty(self):
        self.assertEqual(total_cents([]), 0)

    def test_refunds(self):
        self.assertEqual(total_cents([120, -30, 10]), 100)
