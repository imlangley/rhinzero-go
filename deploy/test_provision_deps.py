"""Hermetic regression test for provision-deps.sh's no-downgrade guard.

`--selftest` exercises only install_allowed: a fresh target is installable, an
existing target is kept unless RHIN_PROVISION_FORCE=1. No network or binaries.
"""
import os
import shutil
import subprocess
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "provision-deps.sh")


class TestProvisionGuard(unittest.TestCase):
    def test_selftest(self):
        bash = shutil.which("bash")
        if not bash:
            self.skipTest("bash not available")
        proc = subprocess.run(
            [bash, SCRIPT, "--selftest"],
            capture_output=True, text=True,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertIn("selftest ok", proc.stdout)


if __name__ == "__main__":
    unittest.main()
