import unittest

from lab_report import render


class ReportTests(unittest.TestCase):
    def test_expected_block(self):
        case = dict(name="wrong-build", passed=True, elapsed_ms=25, events=[{
            "from": "guest", "to": "host", "event": "check", "bytes": 234,
            "outcome": "blocked", "detail": "different build",
        }])
        page = render(dict(passed=True, scenarios=[case]))
        for text in ("All scenarios passed", "Guest → Host", "234 B", "BLOCKED", "different build"):
            self.assertIn(text, page)

    def test_failed_case_and_untrusted_detail(self):
        case = dict(name="test", passed=False, elapsed_ms=0, events=[], error="<script>alert(1)</script>")
        page = render(dict(passed=False, scenarios=[case]))
        self.assertIn("Some scenarios need attention", page)
        self.assertIn("<details open>", page)
        self.assertNotIn("<script>", page)
        self.assertIn("&lt;script&gt;", page)
        self.assertIn("default-src 'none'", page)
