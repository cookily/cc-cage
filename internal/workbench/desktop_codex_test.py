import importlib.util
import json
import os
from pathlib import Path
import shlex
import tempfile
import unittest
from unittest.mock import patch
import uuid

spec = importlib.util.spec_from_file_location("adapter", Path(__file__).with_name("desktop_codex.py"))
adapter = importlib.util.module_from_spec(spec)
spec.loader.exec_module(adapter)


class DesktopConnectorTests(unittest.TestCase):
    def test_register_only_active_desktop_account_in_exact_project(self):
        with tempfile.TemporaryDirectory() as folder, patch.dict(os.environ, {"HOME": folder}):
            home = Path(folder).resolve()
            project = str(home / "project")
            grant = str(uuid.uuid4())
            session = str(uuid.uuid4())
            def live_record(config, entrypoint, cwd):
                directory = config / "sessions"
                directory.mkdir(parents=True, exist_ok=True)
                (directory / f"{os.getpid()}.json").write_text(json.dumps({
                    "pid": os.getpid(), "sessionId": session, "cwd": cwd,
                    "entrypoint": entrypoint, "kind": "interactive"}))
            account = "a" * 24
            config = home / ".local/share/workbench/claude-accounts" / account / "config"
            live_record(home / ".claude", "claude-desktop", project)
            live_record(config, "cli", project)
            with patch.object(adapter, "register", return_value=True) as add:
                adapter.sync({account: {project: grant}})
                add.assert_not_called()
                live_record(config, "claude-desktop", project + "-other")
                adapter.sync({account: {project: grant}})
                add.assert_not_called()
                live_record(config, "claude-desktop", project)
                adapter.sync({account: {project: grant}})
                add.assert_called_once_with(config.resolve(), project, grant, "")

    def test_keep_user_connector(self):
        with tempfile.TemporaryDirectory() as folder:
            config = Path(folder)
            (config / ".claude.json").write_text(json.dumps({"projects": {"/project":{
                "mcpServers":{"codex":{"command":"user-owned"}}}}}))
            with patch.object(adapter.subprocess,"run") as run:
                self.assertFalse(adapter.register(config,"/project",str(uuid.uuid4()),"offline script"))
                run.assert_not_called()

    def test_the_default_folder_uses_the_file_beside_it(self):
        # Claude keeps ~/.claude.json there; with ~/.claude named explicitly
        # it would use ~/.claude/.claude.json, which no session reads (#662).
        with tempfile.TemporaryDirectory() as folder, patch.object(adapter, "ROOT", Path(folder) / "state"), \
                patch.object(adapter.Path, "home", return_value=Path(folder).resolve()), \
                patch.dict(adapter.os.environ, {"CLAUDE_CONFIG_DIR": "/inherited"}), \
                patch.object(adapter.shutil, "which", return_value="/usr/bin/claude"):
            (Path(folder) / "state").mkdir()
            config, grant = Path(folder).resolve() / ".claude", str(uuid.uuid4())
            config.mkdir()
            args = ["-I", str(Path(adapter.__file__).resolve()), "serve", grant]
            entry = {"projects": {"/project": {"mcpServers": {"codex": {"command": adapter.sys.executable, "args": args}}}}}
            (config / ".claude.json").write_text(json.dumps(entry))
            with patch.object(adapter.subprocess, "run") as run:
                run.return_value.returncode = 0
                self.assertTrue(adapter.register(config, "/project", grant, "offline script"))
                env = run.call_args.kwargs["env"]
                self.assertNotIn("CLAUDE_CONFIG_DIR", env)
                self.assertNotIn("CLAUDE_CONFIG_DIR", env["ROUTE_COMMAND"])
                run.reset_mock()
                (Path(folder) / ".claude.json").write_text(json.dumps(entry))
                self.assertTrue(adapter.register(config, "/project", grant, "offline script"))
                run.assert_not_called()

    def test_registering_runs_without_network_and_waits_after_a_failure(self):
        # `claude mcp add-json` contacts Anthropic with the account's login,
        # from outside the account's own exit.
        with tempfile.TemporaryDirectory() as folder, patch.object(adapter, "ROOT", Path(folder)), \
                patch.object(adapter.shutil, "which", return_value="/usr/bin/claude"):
            config, project, grant = Path(folder) / "config", "/work/it's here", str(uuid.uuid4())
            with patch.object(adapter.subprocess, "run") as run:
                self.assertFalse(adapter.register(config, project, grant, ""))
                run.assert_not_called()  # No way to cut the network off.
                run.return_value.returncode = 1
                self.assertFalse(adapter.register(config, project, grant, "offline script"))
                self.assertEqual(run.call_args.args[0], ["/bin/bash", "--noprofile", "--norc", "-c", "offline script"])
                self.assertEqual(run.call_args.kwargs["cwd"], "/")
                payload = run.call_args.kwargs["env"]["ROUTE_COMMAND"]
                self.assertIn("export CLAUDE_CONFIG_DIR=" + shlex.quote(str(config)) + "; ", payload)
                self.assertIn("cd " + shlex.quote(project) + " && exec timeout -k 1 8 /usr/bin/claude mcp add-json ", payload)
                # Not again with the next sync, but after a pause.
                self.assertFalse(adapter.register(config, project, grant, "offline script"))
                self.assertEqual(run.call_count, 1)
                failed = Path(folder) / (grant + ".retry")
                past = failed.stat().st_mtime - adapter.REGISTER_RETRY
                os.utime(failed, (past, past))
                run.return_value.returncode = 0
                self.assertTrue(adapter.register(config, project, grant, "offline script"))
                self.assertFalse(failed.exists())
                # One that hangs also waits.
                run.side_effect = adapter.subprocess.TimeoutExpired("claude", 11)
                with self.assertRaises(adapter.subprocess.TimeoutExpired):
                    adapter.register(config, project, grant, "offline script")
                self.assertTrue(failed.exists())


if __name__ == "__main__":
    unittest.main()
