"""Self-check the ledger generator with synthetic files, never bot runtime data."""
import csv
import hashlib
import json
import tempfile
import unittest
from contextlib import redirect_stdout
from io import StringIO
from pathlib import Path
from unittest.mock import patch

import inventory


class InventoryTest(unittest.TestCase):
    def test_ranges_staleness_binary_and_private_config(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary)
            source = root / "source"
            source.mkdir()
            (source / "full.js").write_bytes(b"one\ntwo\nthree\n")
            (source / "partial.js").write_bytes(b"one\ntwo\n")
            (source / "stale.js").write_bytes(b"changed\n")
            (source / "image.jpg").write_bytes(b"\xff\0\xff")
            (source / "tests").mkdir()
            (source / "tests" / "sample.js").write_bytes(b"assert\n")
            (root / "notes.md").write_text("Synthetic notes", encoding="utf-8")
            entries = []
            for name, ranges in [("full.js", [[2, 3], [1, 1]]), ("partial.js", [[1, 1]]), ("tests/sample.js", [[1, 1]])]:
                entries.append({"path": name, "sha256": hashlib.sha256((source / name).read_bytes()).hexdigest(), "ranges": ranges, "notes": "notes.md", "caller_traced": True})
            entries.append({"path": "stale.js", "sha256": "0" * 64, "ranges": [[1, 1]], "notes": "notes.md"})
            (root / "test-records.json").write_text(json.dumps(entries), encoding="utf-8")
            names = ["full.js", "partial.js", "stale.js", "image.jpg", "tests/sample.js", "toolkit/set/config.json"]

            def fake_git(*args):
                if args == ("rev-parse", "HEAD"):
                    return inventory.BASELINE.encode()
                if args == ("ls-files", "-z"):
                    return "\0".join(names).encode()
                if args == ("show", f"{inventory.BASELINE}:toolkit/set/config.json"):
                    return b'{"owner": []}\n'
                self.fail(f"Unexpected git command: {args}")

            with patch.object(inventory, "ROOT", root), patch.object(inventory, "SOURCE", source), patch.object(inventory, "git", fake_git), redirect_stdout(StringIO()):
                inventory.main()
            with (root / "inventory.tsv").open(encoding="utf-8", newline="") as stream:
                rows = {row["path"]: row for row in csv.DictReader(stream, delimiter="\t")}
            self.assertEqual(rows["full.js"]["reading"], "fully-read")
            self.assertEqual(rows["full.js"]["ranges"], "1-3")
            self.assertEqual(rows["partial.js"]["reading"], "partial")
            self.assertEqual(rows["stale.js"]["reading"], "stale")
            self.assertEqual(rows["image.jpg"]["lines"], "n/a")
            self.assertEqual(rows["tests/sample.js"]["test_source_read"], "yes")
            self.assertEqual(rows["tests/sample.js"]["test_executed"], "no")
            self.assertEqual(rows["toolkit/set/config.json"]["source"], "git-baseline-template")
            self.assertFalse((source / "toolkit").exists())

    def test_head_change_refuses_before_reading_files(self):
        with patch.object(inventory, "git", return_value=b"different-head"):
            with self.assertRaisesRegex(SystemExit, "Source HEAD changed"):
                inventory.main()


if __name__ == "__main__":
    unittest.main()
