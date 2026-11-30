import importlib.util
import os
from pathlib import Path
import tempfile
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location("device_reset", Path(__file__).with_name("device_reset.py"))
MOD = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MOD)


class DeviceResetTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        root = Path(self.tmp.name)
        self.work_home = root / "home" / "alex42"
        self.browser_home = root / "home" / "robin19"
        self.etc_dir = root / "etc"
        self.dbus_dir = root / "var" / "lib" / "dbus"
        self.ext_root = root / "usr" / "local" / "lib"
        for d in (
            self.work_home,
            self.browser_home,
            self.etc_dir / "netplan",
            self.etc_dir / "ssh",
            self.dbus_dir,
            self.ext_root,
        ):
            d.mkdir(parents=True, exist_ok=True)
        # Seed sample files
        (self.browser_home / "profile" / "Default").mkdir(parents=True)
        (self.browser_home / "profile" / "Default" / "Cookies").write_bytes(b"cookie-data")
        (self.browser_home / "phone-profiles" / ("a" * 64) / "Default").mkdir(parents=True)
        (self.browser_home / "phone-profiles" / ("a" * 64) / "Default" / "Cookies").write_bytes(b"phone-cookie")
        (self.work_home / ".claude").mkdir()
        (self.work_home / ".claude" / "settings.json").write_text("{}", encoding="utf-8")
        (self.work_home / ".claude.json").write_text('{"userID":"old"}', encoding="utf-8")
        (self.work_home / ".local" / "share" / "cage" / "claude-accounts" / ("a" * 24) / "config").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "cage" / "claude-accounts" / ("a" * 24) / "config" / ".claude.json").write_text('{"userID":"acct-old"}', encoding="utf-8")
        # Current components keep accounts here; a reset used to leave them.
        (self.work_home / ".local" / "share" / "workbench" / "claude-accounts" / ("c" * 24) / "config").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "workbench" / "claude-accounts" / ("c" * 24) / "config" / ".credentials.json").write_text("{}", encoding="utf-8")
        (self.work_home / ".local" / "share" / "cage" / "claude-shared" / "skills").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "cage" / "claude-shared" / "skills" / "keep.md").write_text("keep", encoding="utf-8")
        (self.work_home / ".config" / "Claude").mkdir(parents=True)
        (self.work_home / ".config" / "Claude" / "state.json").write_text("{}", encoding="utf-8")
        (self.work_home / ".config" / "Claude" / "ant-did").write_text("old-ant-did", encoding="utf-8")
        (self.work_home / ".local" / "share" / "desktop-profiles" / ("b" * 24) / "data").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "desktop-profiles" / ("b" * 24) / "data" / "ant-did").write_text("acct-ant-did", encoding="utf-8")
        (self.work_home / ".local" / "share" / "keyrings").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "keyrings" / "login.keyring").write_bytes(b"keyring-secret")
        (self.work_home / ".local" / "share" / "code-server").mkdir(parents=True)
        (self.work_home / ".local" / "share" / "code-server" / "layout.json").write_text("{}", encoding="utf-8")
        (self.work_home / ".bash_history").write_text("ls\n", encoding="utf-8")
        # Protected user project file outside target list
        (self.work_home / "my-project").mkdir()
        (self.work_home / "my-project" / "main.go").write_text("package main\n", encoding="utf-8")
        # OS identity files
        (self.etc_dir / "hostname").write_text("OLD-HOST\n", encoding="utf-8")
        (self.etc_dir / "hosts").write_text("127.0.0.1\tlocalhost\n127.0.1.1\tOLD-HOST\n", encoding="utf-8")
        (self.etc_dir / "machine-id").write_text("0123456789abcdef0123456789abcdef\n", encoding="utf-8")
        (self.etc_dir / "netplan" / "50-cloud-init.yaml").write_text(
            "ethernets:\n  eth0:\n    match:\n      macaddress: '02:aa:bb:cc:dd:ee'\n",
            encoding="utf-8",
        )
        (self.etc_dir / "ssh" / "ssh_host_ed25519_key").write_text("old-key", encoding="utf-8")
        (self.ext_root / "browser-panes-0123456789abcdef").mkdir()
        (self.ext_root / "browser-panes-0123456789abcdef" / "manifest.json").write_text("{}", encoding="utf-8")

        self.resetter = MOD.DeviceResetter(
            self.work_home,
            self.browser_home,
            etc_dir=self.etc_dir,
            dbus_dir=self.dbus_dir,
            ext_root=self.ext_root,
            live_system=False,
        )

    def tearDown(self):
        self.tmp.cleanup()

    def test_inspect_and_recoverable_reset_and_restore(self):
        inv = self.resetter.inspect()
        self.assertEqual(inv["hostname"], "OLD-HOST")
        self.assertEqual(inv["machine_id_prefix"], "01234567")
        by_id = {item["id"]: item for item in inv["items"]}
        self.assertTrue(by_id["browser_profile"]["present"])
        self.assertTrue(by_id["claude_code"]["present"])
        self.assertTrue(by_id["editor_state"]["present"])

        # Uncheck editor_state (user can uncheck individual items)
        res = self.resetter.reset({
            "items": ["browser_profile", "claude_code", "claude_desktop", "system_traces"],
            "irreversible": False,
            "rotate_os": True,
            "hostname": "NEW-PC123",
            "machine_id": "fedcba9876543210fedcba9876543210",
            "old_mac": "02:aa:bb:cc:dd:ee",
            "new_mac": "02:11:22:33:44:55",
            "old_extension_suffix": "0123456789abcdef",
        })
        self.assertEqual(res["status"], "ok")
        self.assertTrue(res["batch_id"])
        self.assertEqual(res["hostname"], "NEW-PC123")
        self.assertEqual(res["machine_id_prefix"], "fedcba98")
        # Cleaned items moved away
        self.assertFalse((self.browser_home / "profile").exists())
        self.assertFalse((self.browser_home / "phone-profiles").exists())
        self.assertFalse((self.work_home / ".claude.json").exists())
        self.assertFalse((self.work_home / ".local" / "share" / "cage" / "claude-accounts").exists())
        self.assertFalse((self.work_home / ".local" / "share" / "workbench" / "claude-accounts").exists())
        self.assertFalse((self.work_home / ".config" / "Claude").exists())
        self.assertFalse((self.work_home / ".local" / "share" / "desktop-profiles").exists())
        self.assertFalse((self.work_home / ".local" / "share" / "keyrings").exists())
        self.assertFalse((self.work_home / ".bash_history").exists())
        # Shared skills, unchecked editor_state & project files preserved
        self.assertTrue((self.work_home / ".local" / "share" / "cage" / "claude-shared" / "skills" / "keep.md").exists())
        self.assertTrue((self.work_home / ".local" / "share" / "code-server" / "layout.json").exists())
        self.assertEqual((self.work_home / "my-project" / "main.go").read_text(encoding="utf-8"), "package main\n")
        # OS files updated
        self.assertIn("127.0.1.1\tNEW-PC123", (self.etc_dir / "hosts").read_text(encoding="utf-8"))
        self.assertIn("02:11:22:33:44:55", (self.etc_dir / "netplan" / "50-cloud-init.yaml").read_text(encoding="utf-8"))
        self.assertFalse((self.etc_dir / "ssh" / "ssh_host_ed25519_key").exists())
        self.assertFalse((self.ext_root / "browser-panes-0123456789abcdef").exists())
        self.assertEqual((self.dbus_dir / "machine-id").read_text(encoding="utf-8").strip(), "fedcba9876543210fedcba9876543210")

        # The environment makes some places again right after a reset. A
        # restore swaps: the old data comes back, the new goes into a batch.
        (self.work_home / ".bash_history").write_text("new-history\n", encoding="utf-8")
        (self.work_home / ".claude").mkdir()
        (self.work_home / ".claude" / "settings.json").write_text('{"theme":"dark"}', encoding="utf-8")
        accounts = self.work_home / ".local" / "share" / "workbench" / "claude-accounts"
        (accounts / ("c" * 24) / "config").mkdir(parents=True)
        restored = self.resetter.restore(res["batch_id"])
        self.assertEqual(restored["status"], "ok")
        self.assertTrue(restored["replaced_batch_id"])
        replaced = {o["path"] for o in restored["outcomes"] if o.get("replaced")}
        self.assertEqual(replaced, {"~/.bash_history", "~/.claude", "~/.local/share/workbench/claude-accounts"})
        self.assertEqual((self.work_home / ".bash_history").read_text(encoding="utf-8"), "ls\n")
        self.assertEqual((self.work_home / ".claude" / "settings.json").read_text(encoding="utf-8"), "{}")
        self.assertTrue((accounts / ("c" * 24) / "config" / ".credentials.json").exists())
        batches = self.resetter.list_batches()
        self.assertEqual([(b["id"], b["kind"]) for b in batches], [(restored["replaced_batch_id"], "restore")])
        self.assertEqual(sorted(batches[0]["item_ids"]), ["claude_code", "system_traces"])
        self.assertTrue((self.browser_home / "profile" / "Default" / "Cookies").exists())
        self.assertTrue((self.browser_home / "phone-profiles" / ("a" * 64) / "Default" / "Cookies").exists())
        self.assertTrue((self.work_home / ".local" / "share" / "cage" / "claude-accounts" / ("a" * 24) / "config" / ".claude.json").exists())
        self.assertTrue((self.work_home / ".local" / "share" / "workbench" / "claude-accounts" / ("c" * 24) / "config" / ".credentials.json").exists())
        self.assertTrue((self.work_home / ".local" / "share" / "desktop-profiles" / ("b" * 24) / "data" / "ant-did").exists())
        self.assertTrue((self.work_home / ".local" / "share" / "keyrings" / "login.keyring").exists())

        # The data the restore set aside goes back the same way.
        back = self.resetter.restore(restored["replaced_batch_id"])
        self.assertEqual(back["status"], "ok")
        self.assertEqual((self.work_home / ".bash_history").read_text(encoding="utf-8"), "new-history\n")
        self.assertEqual((self.work_home / ".claude" / "settings.json").read_text(encoding="utf-8"), '{"theme":"dark"}')
        self.assertEqual([b["id"] for b in self.resetter.list_batches()], [back["replaced_batch_id"]])

        # Explicit delete removes remaining batch
        deleted = self.resetter.delete_batch(back["replaced_batch_id"])
        self.assertEqual(deleted["status"], "ok")
        self.assertEqual(self.resetter.list_batches(), [])

    def test_restore_keeps_claude_data_while_the_history_mounts_stay(self):
        res = self.resetter.reset({"items": ["claude_code", "system_traces"], "irreversible": False})
        (self.work_home / ".claude").mkdir()
        with mock.patch.object(MOD, "release_account_mounts", return_value=False):
            restored = self.resetter.restore(res["batch_id"])
        self.assertEqual(restored["status"], "partial")
        busy = {o["path"] for o in restored["outcomes"] if o["status"] == "skipped"}
        self.assertIn("~/.claude", busy)
        self.assertIn("~/.local/share/workbench/claude-accounts", busy)
        self.assertEqual((self.work_home / ".bash_history").read_text(encoding="utf-8"), "ls\n")
        self.assertFalse((self.work_home / ".claude" / "settings.json").exists())
        left = [b for b in self.resetter.list_batches() if b["id"] == res["batch_id"]]
        self.assertEqual(left[0]["item_ids"], ["claude_code", "system_traces"])

    def test_restore_does_not_nest_into_a_place_made_again(self):
        res = self.resetter.reset({"items": ["claude_code"], "irreversible": False})
        claude = self.work_home / ".claude"
        claude.mkdir()
        real_move = MOD.shutil.move

        def move(src, dst):
            real_move(src, dst)
            if src == str(claude):
                claude.mkdir()  # the theme service makes it again at once

        with mock.patch.object(MOD.shutil, "move", side_effect=move):
            restored = self.resetter.restore(res["batch_id"])
        self.assertEqual(restored["status"], "partial")
        self.assertEqual([o["reason"] for o in restored["outcomes"] if o["status"] == "error"], ["exists"])
        self.assertEqual(list(claude.iterdir()), [])
        kept = {b["id"] for b in self.resetter.list_batches()}
        self.assertIn(res["batch_id"], kept)
        self.assertIn(restored["replaced_batch_id"], kept)

    def test_claude_processes_of_the_environment_user(self):
        proc = Path(self.tmp.name) / "proc"
        native = self.work_home / ".local" / "share" / "claude" / "versions" / "2.1.0"

        def fake(pid, comm, cmdline=b"", exe=None):
            d = proc / str(pid)
            d.mkdir(parents=True)
            (d / "comm").write_text(comm + "\n", encoding="utf-8")
            (d / "cmdline").write_bytes(cmdline)
            if exe is not None:
                (d / "exe").write_text(str(exe), encoding="utf-8")

        fake(10, "claude")
        fake(11, "node", b"node\0/home/x/.npm/lib/node_modules/@anthropic-ai/claude-code/cli.js\0")
        fake(12, "2.1.0", exe=native)
        fake(13, "bash", b"bash\0-c\0claude-account usage\0")
        fake(14, "claude-account")
        fake(15, "claude")
        with mock.patch.object(MOD.os, "readlink", side_effect=lambda p: Path(p).read_text(encoding="utf-8")):
            found = MOD.claude_pids(self.work_home, own={15}, proc_root=proc)
        self.assertEqual(sorted(found), [10, 11, 12])

    def test_irreversible_reset_leaves_no_batch(self):
        res = self.resetter.reset({
            "items": ["browser_profile", "claude_code"],
            "irreversible": True,
            "rotate_os": False,
        })
        self.assertEqual(res["status"], "ok")
        self.assertEqual(res["batch_id"], "")
        self.assertFalse((self.browser_home / "profile").exists())
        self.assertFalse((self.work_home / ".claude").exists())
        self.assertEqual(self.resetter.list_batches(), [])
        # Project file still intact
        self.assertTrue((self.work_home / "my-project" / "main.go").exists())

    def test_container_reset_preserves_pinned_ssh_host_keys(self):
        result = self.resetter.reset({
            "items": [],
            "rotate_os": True,
            "rotate_ssh": False,
            "hostname": "NEW-PC123",
            "machine_id": "fedcba9876543210fedcba9876543210",
        })
        self.assertTrue(result["os_rotated"])
        self.assertEqual(result["hostname"], "NEW-PC123")
        self.assertEqual(result["machine_id_prefix"], "fedcba98")
        key = self.etc_dir / "ssh" / "ssh_host_ed25519_key"
        self.assertTrue(key.exists(), "container reset invalidated the pinned SSH identity")
        self.assertEqual(key.read_text(encoding="utf-8"), "old-key")

    def test_rejects_invalid_inputs(self):
        with self.assertRaises(MOD.Refused):
            self.resetter.reset({"items": ["../evil"]})
        with self.assertRaises(MOD.Refused):
            self.resetter.reset({"items": [], "rotate_os": True, "hostname": "bad;host"})
        with self.assertRaises(MOD.Refused):
            self.resetter.reset({"items": [], "rotate_os": True, "machine_id": "not-hex"})
        with self.assertRaises(MOD.Refused):
            self.resetter.restore("../escape")

    def test_skips_symlink_targets(self):
        # Symlink target must be skipped safely without touching outside files
        outside = Path(self.tmp.name) / "outside-secret.txt"
        outside.write_text("keep-me", encoding="utf-8")
        (self.work_home / ".bash_history").unlink()
        try:
            os.symlink(outside, self.work_home / ".bash_history")
        except OSError as exc:
            if os.name == "nt" and getattr(exc, "winerror", None) == 1314:
                self.skipTest("creating file symlinks on Windows requires Developer Mode or SeCreateSymbolicLinkPrivilege (WinError 1314)")
            raise
        res = self.resetter.reset({"items": ["system_traces"], "irreversible": True})
        self.assertEqual(res["status"], "partial")
        self.assertTrue(outside.exists())

    def test_irreversible_removes_readonly_desktop_profile_files(self):
        locked = self.work_home / ".local" / "share" / "desktop-profiles" / ("b" * 24) / "data" / "locked"
        locked.write_text("ro", encoding="utf-8")
        os.chmod(locked, 0o400)
        res = self.resetter.reset({"items": ["claude_desktop"], "irreversible": True, "rotate_os": False})
        self.assertEqual(res["status"], "ok")
        self.assertFalse((self.work_home / ".local" / "share" / "desktop-profiles").exists())
        self.assertFalse((self.work_home / ".local" / "share" / "keyrings").exists())

    def test_stop_guest_services_includes_claude_desktop_and_account_units(self):
        live = MOD.DeviceResetter(
            self.work_home,
            self.browser_home,
            etc_dir=self.etc_dir,
            dbus_dir=self.dbus_dir,
            ext_root=self.ext_root,
            live_system=True,
        )
        valid_unit = f"desktop-{'a' * 24}.service"
        invalid_unit = "desktop-not-valid.service"
        calls = []

        def fake_run(cmd, **kwargs):
            calls.append(cmd)
            if cmd[:2] == ["systemctl", "list-units"]:
                return mock.Mock(stdout=f"{valid_unit} loaded active running Account Desktop\n{invalid_unit} loaded active running Bad\n")
            return mock.Mock(stdout="")

        with mock.patch.object(MOD.subprocess, "run", side_effect=fake_run):
            live.stop_guest_services()

        stop_calls = [c for c in calls if c[:2] == ["systemctl", "stop"]]
        self.assertEqual(len(stop_calls), 1)
        stopped = stop_calls[0][2:]
        self.assertIn("desktop-session", stopped)
        self.assertIn(valid_unit, stopped)
        self.assertNotIn(invalid_unit, stopped)
        self.assertIn("browser-session", stopped)


class MountInfoTests(unittest.TestCase):
    def test_mount_points_under_accounts_deepest_first(self):
        accounts = "/home/u/.local/share/workbench/claude-accounts"
        mountinfo = "\n".join([
            "36 25 0:32 / / rw - ext4 /dev/vda1 rw",
            "90 36 0:32 /home/u/.claude/projects " + accounts + "/" + "a" * 24 + "/config/projects rw - ext4 /dev/vda1 rw",
            "91 36 0:32 /home/u/.claude/file-history " + accounts + "/" + "a" * 24 + "/config/file-history rw - ext4 /dev/vda1 rw",
            "92 36 0:32 / " + accounts + "/with\\040space rw - ext4 /dev/vda1 rw",
            "93 36 0:32 / " + accounts + "2/" + "b" * 24 + "/config/projects rw - ext4 /dev/vda1 rw",
        ])
        points = MOD._mount_points_under(accounts, mountinfo)
        self.assertEqual(len(points), 3)
        self.assertIn(accounts + "/with space", points)
        self.assertTrue(all(p.startswith(accounts + "/") for p in points))
        self.assertEqual(points, sorted(points, key=len, reverse=True))


if __name__ == "__main__":
    unittest.main()
