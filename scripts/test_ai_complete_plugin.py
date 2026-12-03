"""Include the ai-complete plugin tests in make smoke without import-name conflicts."""
import subprocess
import sys
from pathlib import Path
import unittest


class AICompletePluginTests(unittest.TestCase):
    def test_commands(self):
        root = Path(__file__).resolve().parents[1]
        subprocess.run([sys.executable, "-B", "-m", "unittest", "discover", "-s",
                        str(root / "examples/ai-complete"), "-p", "test_*.py"], check=True, cwd=root)
