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

import get_versions  # noqa: E402  # pylint: disable=wrong-import-position

AVAILABLE = ["9.6.0", "9.5.9", "9.4.9", "9.1.9", "9.0.8", "8.19.9", "8.18.8"]


class SupportedBranchesTest(unittest.TestCase):
    """Reading the release branches from renovate.json."""

    def setUp(self):
        tmp = tempfile.TemporaryDirectory()  # pylint: disable=consider-using-with
        self.addCleanup(tmp.cleanup)
        self.path = os.path.join(tmp.name, "renovate.json")

    def write_renovate(self, branches):
        """Writes a renovate.json holding the given baseBranchPatterns."""
        with open(self.path, "w", encoding="utf-8") as fh:
            json.dump({"baseBranchPatterns": branches}, fh)

    def test_drops_main_and_non_release_entries(self):
        """main and regex style entries are not release branches."""
        self.write_renovate(["main", "9.6", "9.5", "8.19", "/^feature\\/.*/"])
        self.assertEqual(get_versions.get_supported_branches(self.path), ["9.6", "9.5", "8.19"])

    def test_no_release_branches_is_an_error(self):
        """A config without release branches must fail instead of producing an empty matrix."""
        self.write_renovate(["main"])
        with self.assertRaises(ValueError):
            get_versions.get_supported_branches(self.path)


class SelectVersionsTest(unittest.TestCase):
    """Mapping branches to agent versions."""

    def test_latest_agent_of_each_branch_only(self):
        """Only the latest patch of each supported branch is selected."""
        result = get_versions.select_versions_for_branches(AVAILABLE, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.6.0", "9.5.9", "8.19.9"])

    def test_new_minor_without_branch_is_covered_by_main(self):
        """A released minor newer than every branch is tested too (main)."""
        versions = ["9.7.0"] + AVAILABLE
        result = get_versions.select_versions_for_branches(versions, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.7.0", "9.6.0", "9.5.9", "8.19.9"])

    def test_branch_without_released_agent_is_skipped(self):
        """A branch whose agent is not released yet is skipped, not fatal."""
        versions = [v for v in AVAILABLE if not v.startswith("9.6")]
        result = get_versions.select_versions_for_branches(versions, ["9.6", "9.5", "8.19"])
        self.assertEqual(result, ["9.5.9", "8.19.9"])

    def test_nothing_selected_is_an_error(self):
        """No selected version must fail the job."""
        with self.assertRaises(ValueError):
            get_versions.select_versions_for_branches(["8.18.8"], ["9.6"])


if __name__ == "__main__":
    unittest.main()
