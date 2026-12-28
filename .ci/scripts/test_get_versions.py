"""Unit tests for get_versions.py. Run with: python -m unittest discover -s .ci/scripts -p 'test_*.py'"""

import json
import os
import sys
import tempfile
import types
import unittest

# The helpers under test are pure; stub requests so the tests run without it installed.
sys.modules.setdefault("requests", types.ModuleType("requests"))
sys.path.insert(0, os.path.dirname(__file__))

import get_versions  # noqa: E402

AVAILABLE = ["9.6.0", "9.5.9", "9.4.9", "9.1.9", "9.0.8", "8.19.9", "8.18.8"]


def write_renovate(branches):
    fh = tempfile.NamedTemporaryFile("w", suffix=".json", delete=False, encoding="utf-8")
    json.dump({"baseBranchPatterns": branches}, fh)
    fh.close()
    return fh.name


class SupportedBranchesTest(unittest.TestCase):
    def test_drops_main_and_non_release_entries(self):
        path = write_renovate(["main", "9.6", "9.5", "8.19", "/^feature\\/.*/"])
        self.addCleanup(os.remove, path)
        self.assertEqual(get_versions.get_supported_branches(path), ["9.6", "9.5", "8.19"])

    def test_no_release_branches_is_an_error(self):
        path = write_renovate(["main"])
        self.addCleanup(os.remove, path)
        with self.assertRaises(ValueError):
            get_versions.get_supported_branches(path)


class SelectVersionsTest(unittest.TestCase):
    def test_latest_agent_of_each_branch_only(self):
        result = get_versions.select_versions_for_branches(AVAILABLE, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.6.0", "9.5.9", "8.19.9"])

    def test_new_minor_without_branch_is_covered_by_main(self):
        versions = ["9.7.0"] + AVAILABLE
        result = get_versions.select_versions_for_branches(versions, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.7.0", "9.6.0", "9.5.9", "8.19.9"])

    def test_branch_without_released_agent_is_skipped(self):
        versions = [v for v in AVAILABLE if not v.startswith("9.6")]
        result = get_versions.select_versions_for_branches(versions, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.5.9", "8.19.9"])

    def test_nothing_selected_is_an_error(self):
        with self.assertRaises(ValueError):
            get_versions.select_versions_for_branches(["8.18.8"], ["9.6"])


if __name__ == "__main__":
    unittest.main()
