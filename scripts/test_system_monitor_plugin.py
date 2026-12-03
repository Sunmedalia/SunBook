"""Include the system-monitor plugin unit tests in make smoke without import-name conflicts."""
from pathlib import Path
import subprocess
import sys
import unittest


class SystemMonitorPluginTests(unittest.TestCase):
    def test_system_monitor_unit_suite(self):
        root = Path(__file__).resolve().parent.parent
        subprocess.run(
            [sys.executable, "-B", "-m", "unittest", "discover", "-s",
             str(root / "examples/system-monitor"), "-p", "test_*.py"],
            check=True,
            cwd=root,
        )


if __name__ == "__main__":
    unittest.main()
