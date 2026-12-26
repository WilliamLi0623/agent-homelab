"""Input checks of the repository sync and worker image refresh scripts.

Every external command that could reach a guest or the network is a stub on PATH.
"""

import fnmatch
import io
import json
import os
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path

OPS = Path(__file__).resolve().parents[2] / "tools" / "ops"
SYNC = OPS / "sync-homelab-repos.sh"
REFRESH = OPS / "refresh-worker-image.sh"
BASH = shutil.which("bash")
# On Windows only Git Bash is usable; System32 and WindowsApps hold the WSL launcher.
USABLE_BASH = BASH is not None and not (
    os.name == "nt" and any(part in BASH.lower() for part in ("system32", "windowsapps"))
)

HEAD = "a" * 40
MANIFEST = "sha256:" + "b" * 64
REFERENCE = "localhost/codex-worker:main-aaaaaaa"

GIT_STUB = """#!/usr/bin/env bash
echo "git $*" >> "$STUB_LOG"
if [ "$3" = "bundle" ]; then echo bundle > "$5"; fi
"""
# Records one JSON line per call, so argument boundaries stay visible.
RECORD = """#!/usr/bin/env bash
"$STUB_PYTHON" - "$STUB_CALLS" "${0##*/}" "$@" <<'PY'
import json, sys
with open(sys.argv[1], "a", encoding="utf-8") as f:
    f.write(json.dumps(sys.argv[2:]) + "\\n")
PY
"""
# pct, qm and ssh run the script they are given, with only the guest stubs doing work.
IN_GUEST = 'GUEST_PATH="$(cd "$STUB_GUEST_BIN" && pwd):$PATH"\n'
MIRRORS = "/opt/codex-repositories"
PCT_STUB = RECORD + IN_GUEST + f"MIRRORS={MIRRORS}" + f"""
case "$*" in
  *head.txt) echo {HEAD} ;;
  *manifest.txt) echo {MANIFEST} ;;
  *reference.txt) echo {REFERENCE} ;;
esac
if [ "$1" = "pull" ]; then echo pulled > "$4"; fi
""" + """
# Controller scripts arrive on stdin. The build guest's script is not run.
if [ "$1 $2 $4 $5" = "exec 210 bash -s" ]; then
  shift 3
  script="$(cat)"
  PATH="$GUEST_PATH" "${@//"$MIRRORS"/"$STUB_MIRRORS"}" <<< "${script//"$MIRRORS"/"$STUB_MIRRORS"}"
fi
"""
QM_STUB = RECORD + IN_GUEST + """
while [ "$1" != "--" ]; do shift; done
shift
rc=0
PATH="$GUEST_PATH" "$@" >/dev/null || rc=$?
printf '{"exitcode": %d}' "$rc"
"""
SSH_STUB = RECORD + IN_GUEST + """
PATH="$GUEST_PATH" bash -c "${@: -1}"
"""
PYTHON_STUB = """#!/usr/bin/env bash
case "$*" in
  "-m http.server"*) exit 0 ;;
  "- "*18899) cat >/dev/null; exit 0 ;;
esac
exec "$STUB_PYTHON" "$@"
"""
GUEST_STUB = """#!/usr/bin/env bash
echo "${0##*/} $*" >> "$STUB_GUEST_LOG"
if [ "${0##*/}" = "sha256sum" ]; then cat >/dev/null; fi
case "${0##*/} $*" in
  $STUB_GUEST_FAIL) exit 1 ;;
esac
"""
GUEST_COMMANDS = (
    "git", "curl", "sha256sum", "sudo", "mkdir", "chmod", "chown", "rm", "cp", "sed", "systemctl",
)

BAD_REFS = [
    "x';id>injected;'",
    "x$(id)",
    "x`id`",
    "x;id",
    "x&id",
    "x|id",
    "x y",
    "x\nid",
    "x>y",
    "x~1",
    "x^",
    "x:y",
    "+x",
    "--upload-pack=x",
    "x..y",
    "x//y",
    "/x",
    "x/",
    "x.",
    ".x",
    "x/.y",
    "x.lock",
    "x.lock/y",
    "refs/heads/",
    "refs/heads/-x",
    "x@y",
    "x+y",
    "x#y",
    "x\u00e9",
]
GOOD_REFS = ["main", "refs/heads/main", "claude/fix-1.2_x", "release/v1.0", "a.locked/b"]


@unittest.skipUnless(USABLE_BASH, "needs a native bash")
class ScriptCase(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for directory, stubs in (
            ("bin", {"git": GIT_STUB, "pct": PCT_STUB, "qm": QM_STUB, "ssh": SSH_STUB, "python3": PYTHON_STUB}),
            ("guest", dict.fromkeys(GUEST_COMMANDS, GUEST_STUB)),
        ):
            (self.root / directory).mkdir()
            for name, body in stubs.items():
                stub = self.root / directory / name
                stub.write_text(body, encoding="utf-8", newline="\n")
                stub.chmod(0o755)
        self.mirrors = self.root / "mirrors"
        self.mirrors.mkdir()
        self.guest_fail = ""
        base = self.root / "base"
        base.mkdir()
        (base / "git-layer.tar").write_bytes(b"layer")
        (base / "worker-repository-policy.json").write_text("{}", encoding="utf-8")
        index = json.dumps({"manifests": [{"digest": "sha256:" + "c" * 64}]}).encode()
        with tarfile.open(base / "base-image.tar", "w") as archive:
            member = tarfile.TarInfo("index.json")
            member.size = len(index)
            archive.addfile(member, io.BytesIO(index))
        self.bundle = self.root / "main.bundle"
        self.bundle.write_bytes(b"bundle")

    def run_script(self, script, *args):
        for name in ("log", "calls", "guest.log"):
            (self.root / name).write_text("", encoding="utf-8")
        env = dict(
            os.environ,
            STUB_LOG=(self.root / "log").as_posix(),
            STUB_CALLS=(self.root / "calls").as_posix(),
            STUB_GUEST_LOG=(self.root / "guest.log").as_posix(),
            STUB_GUEST_BIN=(self.root / "guest").as_posix(),
            STUB_GUEST_FAIL=self.guest_fail.replace(MIRRORS, self.mirrors.as_posix()),
            STUB_MIRRORS=self.mirrors.as_posix(),
            STUB_PYTHON=Path(sys.executable).as_posix(),
            # Git Bash must hand /tmp and /opt arguments to Windows programs unchanged.
            MSYS2_ARG_CONV_EXCL="*",
        )
        env["PATH"] = str(self.root / "bin") + os.pathsep + env.get("PATH", "")
        # A command file, because Git Bash splits or unquotes special characters in its own arguments.
        command = self.root / "command.sh"
        command.write_text(shlex.join(["bash", script.as_posix(), *args]) + "\n", encoding="utf-8", newline="\n")
        return subprocess.run(
            [BASH, command.as_posix()], cwd=self.root, env=env, capture_output=True, text=True, timeout=120
        )

    def sync(self, *args):
        return self.run_script(SYNC, "--lock-file", (self.root / "lock").as_posix(), *args)

    def refresh(self, *args):
        return self.run_script(
            REFRESH,
            "--base-dir", (self.root / "base").as_posix(),
            "--out-dir", (self.root / "out").as_posix(),
            "--bundle", self.bundle.as_posix(),
            *args,
        )

    def calls(self, program):
        lines = (self.root / "calls").read_text(encoding="utf-8").splitlines()
        return [call[1:] for call in map(json.loads, lines) if call[0] == program]

    def guest_log(self):
        log = (self.root / "guest.log").read_text(encoding="utf-8")
        return log.replace(self.mirrors.as_posix(), MIRRORS).splitlines()

    def assert_stops_at(self, run, pattern, cleanup=()):
        """The first guest command matching pattern fails: nothing but cleanup may follow it."""
        self.guest_fail = pattern
        proc = run()
        log = self.guest_log()
        self.assertNotEqual(proc.returncode, 0, log)
        failed = [i for i, line in enumerate(log) if fnmatch.fnmatchcase(line, pattern)]
        self.assertTrue(failed, log)
        self.assertEqual(log[failed[0] + 1:], list(cleanup))

    def assert_refused_untouched(self, proc, message):
        self.assertEqual(proc.returncode, 2, proc.stdout + proc.stderr)
        self.assertIn(message, proc.stderr)
        self.assertEqual((self.root / "calls").read_text(encoding="utf-8"), "")
        self.assertEqual((self.root / "log").read_text(encoding="utf-8"), "")


class RefTests(ScriptCase):
    def test_sync_refuses_unsafe_refs(self):
        for ref in BAD_REFS:
            with self.subTest(ref=ref):
                self.assert_refused_untouched(self.sync("--dry-run", "--ref", ref), "invalid --ref")
        self.assert_refused_untouched(
            self.sync("--mirrors-only", "--k3s-vmid", "221", "--ref", BAD_REFS[0]), "invalid --ref"
        )

    def test_refresh_refuses_unsafe_refs(self):
        for ref in BAD_REFS:
            with self.subTest(ref=ref):
                self.assert_refused_untouched(self.refresh("--dry-run", "--ref", ref), "invalid --ref")
        self.assert_refused_untouched(self.refresh("--ref", BAD_REFS[0]), "invalid --ref")

    def test_ordinary_branch_names_are_accepted(self):
        for ref in GOOD_REFS:
            with self.subTest(ref=ref):
                for proc in (self.sync("--dry-run", "--ref", ref), self.refresh("--dry-run", "--ref", ref)):
                    self.assertEqual(proc.returncode, 0, proc.stderr)
                    self.assertIn(ref, proc.stdout)


class GuestArgumentTests(ScriptCase):
    def test_sync_passes_values_to_the_vm_as_arguments(self):
        proc = self.sync(
            "--mirrors-only", "--repo", "owner-a/first", "--extra-repo", "owner-b/second",
            "--ref", "topic/one", "--k3s-vmid", "221",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        (call,) = self.calls("qm")
        command = call[call.index("--") + 1:]
        self.assertEqual(command[:2], ["bash", "-c"])
        script, arguments = command[2], command[3:]
        for value in ("topic/one", "owner-a", "owner-b", "first.git", "second.git", "192.0.2.10", "221"):
            self.assertNotIn(value, script)
            self.assertTrue(any(value in argument for argument in arguments), (value, arguments))
        log = self.guest_log()
        for name, bundle in (("first", "primary"), ("second", "extra-0")):
            mirror = f"/opt/codex-repositories/{name}.git"
            copy = f"/tmp/vm-sync-{name}.git.bundle"
            self.assertIn(f"curl -fsS --max-time 60 http://192.0.2.10:18898/{bundle}.bundle -o {copy}", log)
            self.assertIn(f"git init --bare --initial-branch=topic/one {mirror}", log)
            self.assertIn(
                f"git -c gc.auto=0 -C {mirror} fetch --update-head-ok {copy} refs/heads/topic/one:refs/heads/topic/one",
                log,
            )
            self.assertIn(f"chown -R root:root {mirror}", log)
        self.assertEqual(log.count("sha256sum -c"), 2)

    def test_refresh_passes_the_ref_to_the_controller_as_an_argument(self):
        proc = self.refresh("--ref", "refs/heads/topic/one", "--k3s-vmid", "221")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        with_ref = [c for c in self.calls("pct") if any("topic/one" in a for a in c)]
        self.assertEqual([c[1] for c in with_ref], ["230", "210"])
        for call in with_ref:
            self.assertEqual(call[2:6], ["--", "bash", "-s", "--"])
            self.assertIn("refs/heads/topic/one", call[6:])

    def test_refresh_passes_import_values_to_the_worker_as_arguments(self):
        for program, options in (("qm", ("--k3s-vmid", "221")), ("ssh", ("--k3s-host", "user@192.0.2.20"))):
            with self.subTest(program=program):
                proc = self.refresh(*options)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                (call,) = self.calls(program)
                if program == "qm":
                    script = call[call.index("--") + 3]
                    for value in ("192.0.2.10", MANIFEST, REFERENCE):
                        self.assertNotIn(value, script)
                log = self.guest_log()
                image = "localhost/codex-worker@" + MANIFEST
                self.assertIn(
                    "curl -fsS --max-time 60 http://192.0.2.10:18899/worker-image.tar -o /tmp/worker-image-refresh.tar",
                    log,
                )
                self.assertIn("sha256sum -c", log)
                self.assertIn(f"sudo k3s ctr -n k8s.io images tag --force {REFERENCE} {image}", log)
                self.assertIn(f"sudo k3s crictl inspecti {image}", log)

    def test_refresh_quotes_values_for_the_ssh_shell(self):
        proc = self.refresh("--pve-bind-ip", "192.0.2.10;sudo injected")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual([line for line in self.guest_log() if line.startswith("sudo injected")], [])


class GuestFailureTests(ScriptCase):
    """A failed step inside a guest ends the run before any later step."""

    def fetch(self, name, ref="refs/heads/main"):
        return f"git -C {MIRRORS}/{name} fetch /tmp/refresh-*.bundle {ref}:{ref}"

    def assert_not_activated(self):
        self.assertEqual([c for c in self.calls("pct") if "ln" in c], [])
        self.assertEqual(self.calls("qm") + self.calls("ssh"), [])

    def test_refresh_updates_the_controller_in_order(self):
        (self.mirrors / "app.git").mkdir()
        proc = self.refresh("--k3s-vmid", "221", "--extra-bundle", f"owner/app=app.git={self.bundle.as_posix()}")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        expected = [
            self.fetch("app.git"),
            "rm -f /tmp/refresh-extra-1-*.bundle",
            self.fetch("agent-homelab.git"),
            "rm -f /tmp/refresh-main-*.bundle",
            "curl *",
            "sha256sum -c",
            "sudo k3s ctr -n k8s.io images import *",
            "rm -f /tmp/worker-image-refresh.tar",
            "sudo k3s ctr -n k8s.io images tag *",
            "sudo k3s crictl inspecti *",
            "cp -a *",
            "chmod 0600 *",
            f"sed -i *@{MANIFEST}*",
            "systemctl restart codex-controller-v3",
            "systemctl is-active codex-controller-v3",
        ]
        log = self.guest_log()
        self.assertEqual(len(log), len(expected), log)
        for line, pattern in zip(log, expected):
            self.assertTrue(fnmatch.fnmatchcase(line, pattern), (line, pattern))

    def test_refresh_stops_when_the_controller_fetch_fails(self):
        self.assert_stops_at(lambda: self.refresh("--k3s-vmid", "221"), self.fetch("agent-homelab.git"))
        self.assert_not_activated()

    def test_refresh_stops_when_an_extra_mirror_fails(self):
        extra = ("--extra-bundle", f"owner/app=app.git={self.bundle.as_posix()}")
        self.assert_stops_at(lambda: self.refresh(*extra), "git clone --bare *")
        self.assert_not_activated()
        (self.mirrors / "app.git").mkdir()
        self.assert_stops_at(lambda: self.refresh(*extra), self.fetch("app.git"))
        self.assert_not_activated()

    def test_refresh_stops_when_the_worker_import_fails(self):
        vm, host = ("--k3s-vmid", "221"), ("--k3s-host", "user@192.0.2.20")
        steps = ("curl *", "sha256sum -c", "sudo k3s ctr * import *", "sudo k3s ctr * tag *", "sudo k3s crictl *")
        # Both ways in run the same script, so one step shows that ssh reports a failure too.
        for options, step in [(vm, step) for step in steps] + [(host, "sha256sum -c")]:
            with self.subTest(options=options, step=step):
                self.assert_stops_at(lambda: self.refresh(*options), step)

    def test_refresh_stops_when_the_activation_fails(self):
        for step in ("cp -a *", "sed -i *", "systemctl restart *", "systemctl is-active *"):
            with self.subTest(step=step):
                self.assert_stops_at(lambda: self.refresh("--k3s-vmid", "221"), step)

    def test_sync_stops_when_a_controller_step_fails(self):
        def run():
            return self.sync("--mirrors-only", "--repo", "owner/app", "--extra-repo", "owner/two", "--k3s-vmid", "221")

        for step in ("git init *", "git * fetch *", "git * fsck *"):
            with self.subTest(step=step):
                self.assert_stops_at(run, step, ["rm -f /tmp/sync-app.git.bundle"])
                self.assertEqual(self.calls("qm"), [])

    def test_sync_stops_when_a_vm_step_fails(self):
        def run():
            return self.sync("--mirrors-only", "--repo", "owner/app", "--extra-repo", "owner/two", "--k3s-vmid", "221")

        # Only the VM steps use these copies, so the Controller steps before them pass.
        copy = "/tmp/vm-sync-app.git.bundle"
        for step in (f"curl * -o {copy}", "sha256sum -c", f"git * fetch * {copy} *", "chown *"):
            with self.subTest(step=step):
                self.assert_stops_at(run, step, ["rm -f /tmp/vm-sync-*.bundle"])
                self.assertEqual(len(self.calls("qm")), 1)


class MirrorNameTests(ScriptCase):
    def test_sync_refuses_two_repositories_with_one_mirror(self):
        for repos in (
            ("--repo", "owner-a/app", "--extra-repo", "owner-b/app"),
            ("--repo", "owner-a/App", "--extra-repo", "owner-b/app"),
            ("--repo", "owner-a/other", "--extra-repo", "owner-a/app", "--extra-repo", "owner-b/App"),
        ):
            for mode in ("--dry-run", "--mirrors-only"):
                with self.subTest(repos=repos, mode=mode):
                    self.assert_refused_untouched(self.sync(mode, *repos), "same mirror")

    def test_distinct_names_keep_their_mirrors(self):
        proc = self.sync("--mirrors-only", "--repo", "owner-a/app", "--extra-repo", "owner-a/app-two")
        self.assertEqual(proc.returncode, 0, proc.stderr)
        mirrors = [c[6] for c in self.calls("pct") if c[0] == "exec"]
        self.assertEqual(mirrors, ["app.git", "app-two.git"])

    def test_refresh_refuses_extra_bundles_that_share_a_mirror(self):
        bundle = self.bundle.as_posix()
        # The refresh keeps the primary repository in agent-homelab.git.
        for dirs in (("app.git", "app.git"), ("app.git", "App.git"), ("agent-homelab.git",)):
            extras = [a for i, d in enumerate(dirs) for a in ("--extra-bundle", f"owner-{i}/app={d}={bundle}")]
            for mode in (("--dry-run",), ()):
                with self.subTest(dirs=dirs, mode=mode):
                    self.assert_refused_untouched(self.refresh(*mode, *extras), "same mirror")

    def test_refresh_refuses_malformed_extra_bundles(self):
        for spec in ("owner/app=../app.git", "owner/app=./app.git", "owner/app=.app.git", "owner/app=app", "owner/app=", "=app.git"):
            with self.subTest(spec=spec):
                self.assert_refused_untouched(
                    self.refresh("--extra-bundle", f"{spec}={self.bundle.as_posix()}"),
                    "invalid --extra-bundle",
                )


if __name__ == "__main__":
    unittest.main()
