import os
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[2] / "tools" / "ops" / "sync-homelab-repos.sh"
BASH = shutil.which("bash")
# On Windows only Git Bash is usable; System32 and WindowsApps hold the WSL launcher.
USABLE_BASH = BASH is not None and not (
    os.name == "nt" and any(part in BASH.lower() for part in ("system32", "windowsapps"))
)

GIT_STUB = """#!/usr/bin/env bash
echo "git $*" >> "$STUB_LOG"
case "$*" in
  *"$STUB_FAIL"*) exit 128 ;;
esac
if [ "$3" = "bundle" ]; then : > "$5"; fi
"""
GUEST_STUB = """#!/usr/bin/env bash
echo "${0##*/} $*" >> "$STUB_LOG"
"""


@unittest.skipUnless(USABLE_BASH, "needs a native bash")
class SyncHomelabReposTests(unittest.TestCase):
    def _run(self, fail: str):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            bin_dir = root / "bin"
            bin_dir.mkdir()
            for name, body in (("git", GIT_STUB), ("pct", GUEST_STUB), ("qm", GUEST_STUB)):
                stub = bin_dir / name
                stub.write_text(body, encoding="utf-8", newline="\n")
                stub.chmod(0o755)
            log = root / "log"
            env = dict(os.environ, STUB_LOG=log.as_posix(), STUB_FAIL=fail)
            env["PATH"] = str(bin_dir) + os.pathsep + env.get("PATH", "")
            proc = subprocess.run(
                [
                    BASH, SCRIPT.as_posix(), "--mirrors-only",
                    "--repo", "owner/primary", "--extra-repo", "owner/extra",
                    "--lock-file", (root / "lock").as_posix(),
                ],
                env=env, capture_output=True, text=True, timeout=60,
            )
            calls = log.read_text(encoding="utf-8").splitlines() if log.exists() else []
            return proc, calls

    def test_all_bundles_reach_the_controller(self):
        proc, calls = self._run("matches-nothing")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(len([c for c in calls if c.startswith("pct push")]), 2)

    def test_bundle_failure_stops_before_any_guest_is_touched(self):
        for fail in ("clone --bare --single-branch --branch main https://github.com/owner/extra.git", "extra-0.git bundle create"):
            with self.subTest(fail=fail):
                proc, calls = self._run(fail)
                self.assertNotEqual(proc.returncode, 0)
                self.assertTrue(any(fail in c for c in calls), calls)
                self.assertEqual([c for c in calls if not c.startswith("git ")], [])


if __name__ == "__main__":
    unittest.main()
