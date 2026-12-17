"""Exercise the sign-in script with an isolated home and fictional CLI."""
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class SignInTest(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.home = Path(temp.name)
        self.state = self.home / ".local/state/beeper-basecamp"
        self.pin = self.state / "selection"
        cli = self.home / ".local/bin/basecamp"
        cli.parent.mkdir(parents=True)
        cli.write_text('''#!/usr/bin/python3
import json, os, sys
from pathlib import Path

args = sys.argv[1:]
assert os.environ["BASECAMP_CACHE_ENABLED"] == "false"
if args == ["profile", "create", "beeper-pings", "--local", "--scope", "full"]:
    Path("signed-in").touch()
    sys.exit(0)
assert args[:4] == ["--profile", "beeper-pings", "--json", "--quiet"]
if args[4:] == ["auth", "status"]:
    if not Path("signed-in").exists():
        sys.exit(1)
    result = {"authenticated": True, "scope": os.environ["TEST_SCOPE"]}
elif args[4:] == ["accounts", "list"]:
    result = [{"id": 7, "name": "Example"}, {"id": 8, "name": "Second"}]
else:
    assert args[4:8] == ["--account", "7", "api", "get"]
    result = {"my/profile.json": {"id": 9}, "circles.json": [{"id": 12}]}[args[8]]
print(json.dumps(result))
''')
        cli.chmod(0o700)

    def run_script(self, scope="full"):
        return subprocess.run([str(Path(__file__).with_name("sign-in").resolve())],
                              env={"HOME": str(self.home), "TEST_SCOPE": scope},
                              input="1\n", capture_output=True, text=True, timeout=10)

    def test_selection(self):
        result = self.run_script()
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn("Found 1", result.stdout)
        self.assertEqual(self.pin.read_text(), "7 9\n")
        self.assertEqual(self.pin.stat().st_mode & 0o777, 0o600)
        self.pin.write_text("7 10\n")
        self.assertNotEqual(self.run_script().returncode, 0)
        self.assertEqual(self.pin.read_text(), "7 10\n")

    def test_shared_directory(self):
        self.state.mkdir(parents=True)
        self.state.chmod(0o755)
        result = self.run_script()
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("private state directory", result.stderr)
        self.assertFalse(self.pin.exists())

    def test_read_only(self):
        self.assertNotEqual(self.run_script("read").returncode, 0)
        self.assertFalse(self.pin.exists())


if __name__ == "__main__":
    unittest.main()
