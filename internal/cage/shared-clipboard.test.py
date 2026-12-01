import base64
import hashlib
import importlib.util
import io
import json
import multiprocessing
import os
from pathlib import Path
import queue
import signal
import sys
import tarfile
import tempfile
import threading
import time
import types
import unittest
from unittest.mock import patch


spec = importlib.util.spec_from_file_location('shared_clipboard', Path(__file__).with_name('shared-clipboard.py'))
clipboard = importlib.util.module_from_spec(spec)
spec.loader.exec_module(clipboard)


class DesktopSelectionTests(unittest.TestCase):
    def test_scoped_bridge_joins_mount_namespace_in_parent_and_keeps_worker_scoped(self):
        with patch.object(clipboard, 'desktop_display', return_value=(':0', '/run/test/Xauthority')), \
             patch.object(clipboard, 'enter_desktop_mount_namespace', return_value=123) as enter_mnt, \
             patch.object(clipboard.os, 'open', return_value=11) as open_ns, \
             patch.object(clipboard.os, 'close') as close, \
             patch.object(clipboard, 'bridge') as bridge:
            clipboard.bridge_desktop('a' * 24)
            enter_mnt.assert_called_once_with('a' * 24)
            open_ns.assert_called_once_with('/proc/123/ns/net', clipboard.os.O_RDONLY)
            self.assertEqual(bridge.call_args.kwargs['displays'], ((':0', 'cage'),))
            self.assertEqual(bridge.call_args.kwargs['authorities'], {':0': '/run/test/Xauthority'})
            self.assertEqual(bridge.call_args.kwargs['namespace_fds'], (11,))
            close.assert_called_once_with(11)
            display_exists = bridge.call_args.kwargs['display_exists']
            with patch.object(clipboard.Path, 'is_dir', return_value=True):
                self.assertTrue(display_exists(':0'))
            with patch.object(clipboard.Path, 'is_dir', return_value=False):
                self.assertFalse(display_exists(':0'))

    def test_enter_desktop_mount_namespace_validates_id_and_resets_tempdir(self):
        with self.assertRaises(ValueError):
            clipboard.enter_desktop_mount_namespace('../bad')
        previous_tempdir = clipboard.tempfile.tempdir
        clipboard.tempfile.tempdir = '/tmp/stale'
        try:
            with patch.object(clipboard.subprocess, 'run') as command, \
                 patch.object(clipboard.os, 'open', return_value=17) as open_ns, \
                 patch.object(clipboard.os, 'setns', create=True) as setns, \
                 patch.object(clipboard.os, 'close') as close:
                command.return_value.stdout = '456\n'
                self.assertEqual(clipboard.enter_desktop_mount_namespace('c' * 24), 456)
                open_ns.assert_called_once_with('/proc/456/ns/mnt', clipboard.os.O_RDONLY)
                setns.assert_called_once_with(17, 0)
                close.assert_called_once_with(17)
                self.assertIsNone(clipboard.tempfile.tempdir)
        finally:
            clipboard.tempfile.tempdir = previous_tempdir

    def test_import_and_export_cli_enter_desktop_mount_namespace(self):
        instance = 'd' * 24
        with patch.object(clipboard, 'enter_desktop_mount_namespace') as enter_mnt, \
             patch.object(clipboard, 'import_files', return_value=['/tmp/cage-clipboard-1/a.txt']) as do_import, \
             patch('builtins.print') as printed:
            clipboard.main(['--import', '--session', 'sess-1', '--desktop', instance])
            enter_mnt.assert_called_once_with(instance)
            do_import.assert_called_once_with(clipboard.sys.stdin.buffer, 'sess-1')
            printed.assert_called_once_with(json.dumps({'paths': ['/tmp/cage-clipboard-1/a.txt']}))

        fake_stdin = type('FakeStdin', (), {'buffer': io.BytesIO(json.dumps(['/tmp/a.txt']).encode())})()
        fake_stdout = type('FakeStdout', (), {'buffer': io.BytesIO()})()
        fake_account = type('FakePwd', (), {'pw_name': 'cage', 'pw_uid': 1000, 'pw_gid': 1000})()
        with patch.object(clipboard, 'enter_desktop_mount_namespace') as enter_mnt, \
             patch.object(clipboard.sys, 'stdin', fake_stdin), \
             patch.object(clipboard.sys, 'stdout', fake_stdout), \
             patch.object(clipboard, 'CacheRegistry') as registry_cls, \
             patch('pwd.getpwnam', return_value=fake_account), \
             patch.object(clipboard.os, 'initgroups'), \
             patch.object(clipboard.os, 'setgid'), \
             patch.object(clipboard.os, 'setuid'), \
             patch.object(clipboard, 'export_files') as do_export:
            clipboard.main(['--export-user', 'cage', '--paths-stdin', '--desktop', instance])
            enter_mnt.assert_called_once_with(instance)
            registry_cls.return_value.reading.assert_called_once_with(['/tmp/a.txt'])
            do_export.assert_called_once_with(['/tmp/a.txt'], fake_stdout.buffer)

        with self.assertRaises(ValueError):
            clipboard.main(['--import', '--unknown'])

    def test_only_requested_display_is_selected(self):
        with tempfile.TemporaryDirectory() as base:
            instance = 'a' * 24
            root = Path(base) / ('desktop-' + instance)
            root.mkdir()
            (root / 'display').write_text('0\n')
            (root / 'Xauthority').write_bytes(b'test')
            self.assertEqual(clipboard.desktop_display(instance, Path(base)), (':0', str(root / 'Xauthority')))

    def test_invalid_instance_and_display_are_rejected(self):
        with self.assertRaises(ValueError):
            clipboard.desktop_display('../cage-desktop')
        with tempfile.TemporaryDirectory() as base:
            root = Path(base) / ('desktop-' + 'b' * 24)
            root.mkdir()
            (root / 'display').write_text('remote:0')
            (root / 'Xauthority').write_bytes(b'test')
            with self.assertRaises(ValueError):
                clipboard.desktop_display('b' * 24, Path(base))


class ContentChoiceTests(unittest.TestCase):
    def test_a_rich_text_copy_with_a_rendered_picture_is_text(self):
        self.assertTrue(clipboard.copies_rich_text(['TARGETS', 'text/rtf', 'UTF8_STRING', 'image/png']))
        self.assertTrue(clipboard.copies_rich_text(['application/rtf', 'text/plain;charset=utf-8', 'image/bmp']))

    def test_pictures_and_web_images_remain_pictures(self):
        self.assertFalse(clipboard.copies_rich_text(['TARGETS', 'image/png', 'text/html', 'UTF8_STRING']))
        self.assertFalse(clipboard.copies_rich_text(['image/png', 'text/rtf']))
        self.assertFalse(clipboard.copies_rich_text([]))

    def test_pixel_signature_ignores_row_padding_and_detects_changes(self):
        packed = clipboard.pixel_signature(2, 2, 6, 3, bytes(range(12)))
        padded = clipboard.pixel_signature(2, 2, 8, 3, bytes(range(6)) + b'\xff\xff' + bytes(range(6, 12)))
        self.assertEqual(packed, padded)
        self.assertNotEqual(packed, clipboard.pixel_signature(2, 2, 6, 3, bytes(12)))
        self.assertNotEqual(packed, clipboard.pixel_signature(1, 4, 3, 3, bytes(range(12))))


class CacheOwnershipTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.registry = clipboard.CacheRegistry(self.root / 'receipts')
        self.cache = self.root / 'created'
        self.cache.mkdir()
        self.file = self.cache / 'fixture.txt'
        self.file.write_bytes(b'complete copied bytes')
        self.paths = [str(self.file)]
        self.registry.register(self.paths, 'current-session')

    def test_current_clipboard_and_reader_references_retain_retired_files(self):
        self.registry.retire(self.paths)
        self.registry.collect(self.paths, 'current-session')
        self.assertTrue(self.file.exists())
        with self.registry.reading(self.paths):
            self.registry.collect([], 'current-session')
            self.assertEqual(self.file.read_bytes(), b'complete copied bytes')
        self.registry.collect([], 'current-session')
        self.assertFalse(self.cache.exists())
        self.assertEqual(self.registry.records(), [])

    def test_delayed_external_path_requires_recopy_but_open_reader_finishes(self):
        self.registry.retire(self.paths)
        with self.file.open('rb') as reader:
            self.registry.collect([], 'current-session')
            self.assertEqual(reader.read(), b'complete copied bytes')
        self.assertFalse(self.file.exists())

    def test_only_created_cache_is_collected(self):
        unrelated = self.root / 'cage-clipboard-qa-test-unrelated'
        unrelated.mkdir()
        (unrelated / 'keep.txt').write_text('user content')
        self.registry.collect([], 'new-session')
        self.assertFalse(self.cache.exists())
        self.assertEqual((unrelated / 'keep.txt').read_text(), 'user content')

    def test_active_and_legacy_unpublished_selections_are_retained(self):
        self.registry.collect([], 'current-session')
        self.assertTrue(self.file.exists())
        record = self.registry.records()[0]
        record['session'] = ''
        self.registry.save(record)
        self.registry.collect([], 'new-session')
        self.assertTrue(self.file.exists())
        self.registry.retire(self.paths)
        self.registry.collect([], 'new-session')
        self.assertFalse(self.cache.exists())

    def test_changed_creation_marker_blocks_deletion(self):
        record = self.registry.records()[0]
        (self.cache / record['marker']).write_text('changed owner')
        self.registry.retire(self.paths)
        with self.assertRaises(ValueError):
            self.registry.collect([], 'current-session')
        self.assertEqual(self.file.read_bytes(), b'complete copied bytes')

    def test_directory_removal_failure_retains_proof_for_retry(self):
        self.registry.retire(self.paths)
        with patch.object(Path, 'rmdir', side_effect=PermissionError('simulated busy directory')):
            with self.assertRaises(PermissionError):
                self.registry.collect([], 'current-session')
        self.registry.collect([], 'current-session')
        self.assertFalse(self.cache.exists())

    def test_malformed_receipt_and_symlink_registry_fail_without_removing_files(self):
        record = self.registry.records()[0]
        path = self.registry.directory / (record['id'] + '.json')
        path.write_text(json.dumps({'id': None}))
        with self.assertRaises(ValueError):
            self.registry.records()
        self.assertTrue(self.file.exists())
        alias = self.root / 'alias'
        alias.symlink_to(self.registry.directory, target_is_directory=True)
        with self.assertRaises(ValueError):
            clipboard.CacheRegistry(alias).records()

    def test_import_registers_exact_owned_directory_and_keeps_original_bytes(self):
        source = io.BytesIO()
        clipboard.export_files(self.paths, source)
        source.seek(0)
        with patch.object(clipboard.tempfile, 'tempdir', str(self.root)):
            registry = clipboard.CacheRegistry()
            registry.begin_session('import-session')
            paths = clipboard.import_files(source, 'import-session')
            self.assertEqual(registry.records()[0]['paths'], paths)
            registry.retire(paths)
            registry.collect([], 'import-session')
        self.assertEqual(self.file.read_bytes(), b'complete copied bytes')
        self.assertFalse(Path(paths[0]).parent.exists())

    def test_failed_archive_is_removed_before_it_can_be_published(self):
        source = io.BytesIO()
        with tarfile.open(fileobj=source, mode='w') as archive:
            entry = tarfile.TarInfo('../outside')
            entry.size = 1
            archive.addfile(entry, io.BytesIO(b'x'))
        source.seek(0)
        with patch.object(clipboard.tempfile, 'tempdir', str(self.root)):
            clipboard.CacheRegistry().ensure_directory()
            before = set(self.root.iterdir())
            with self.assertRaises(ValueError):
                clipboard.import_files(source)
        self.assertEqual(set(self.root.iterdir()), before)

    def test_an_import_finishing_after_disconnect_releases_its_created_directory(self):
        source = io.BytesIO()
        clipboard.export_files(self.paths, source)
        source.seek(0)
        with patch.object(clipboard.tempfile, 'tempdir', str(self.root)):
            registry = clipboard.CacheRegistry()
            registry.begin_session('import-session')
            original = clipboard.extract_files
            created = []
            def disconnected(stream, root):
                created.append(root)
                paths = original(stream, root)
                registry.end_session('import-session')
                return paths
            with patch.object(clipboard, 'extract_files', side_effect=disconnected):
                with self.assertRaises(ValueError):
                    clipboard.import_files(source, 'import-session')
            self.assertFalse(created[0].exists())
            registry.collect([], 'next-session')
            self.assertEqual(registry.records(), [])
        self.assertEqual(self.file.read_bytes(), b'complete copied bytes')

    def test_an_incomplete_copy_keeps_a_live_producer_and_reclaims_a_terminated_one(self):
        record = self.registry.records()[0]
        record['pending'] = True
        self.registry.save(record)
        self.registry.collect([], 'next-session')
        self.assertTrue(self.cache.exists())
        record['producer'] = 2147483647
        self.registry.save(record)
        self.registry.collect([], 'next-session')
        self.assertFalse(self.cache.exists())


class BridgeEventLoopTests(unittest.TestCase):
    def test_wait_timeout_avoids_50ms_polling_when_idle(self):
        self.assertEqual(clipboard.bridge_wait_timeout(2, 2, True, False, 0.0, 10.0), 0.0)
        self.assertEqual(clipboard.bridge_wait_timeout(2, 2, False, False, 0.0, 10.0), 10.0)
        self.assertEqual(clipboard.bridge_wait_timeout(1, 2, False, False, 0.0, 10.0), 1.0)
        self.assertAlmostEqual(clipboard.bridge_wait_timeout(2, 2, False, True, 10.4, 10.0), 0.4, places=3)

    def test_event_driven_bridge_roundtrips_text_png_files_and_worker_eof(self):
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            registry = clipboard.CacheRegistry(root / 'receipts')
            sample_dir = root / 'sample'
            sample_dir.mkdir()
            sample_file = sample_dir / 'hello.txt'
            sample_file.write_bytes(b'clipboard file bytes')
            sample_file_2 = sample_dir / 'guest.txt'
            sample_file_2.write_bytes(b'guest clipboard file bytes')
            registry.register([str(sample_file)], 'initial')

            stdin_r, stdin_w = os.pipe()
            stdout_r, stdout_w = os.pipe()
            stdout_file = os.fdopen(stdout_w, 'w', buffering=1)
            stdout_reader = os.fdopen(stdout_r, 'r', buffering=1)
            worker_ends = {}
            alive = {':77': True}
            display_up = {':77': True}

            class FakeProcess:
                def __init__(self, name):
                    self.name = name
                def is_alive(self):
                    return alive[self.name]
                def join(self, timeout=None):
                    pass
                def terminate(self):
                    alive[self.name] = False
                def kill(self):
                    alive[self.name] = False

            def spawn(name, _user):
                parent, child = multiprocessing.Pipe()
                worker_ends[name] = child
                return FakeProcess(name), parent

            def next_output(timeout=1.0):
                result = []
                def _read():
                    line = stdout_reader.readline()
                    if line:
                        result.append(json.loads(line))
                t = threading.Thread(target=_read, daemon=True)
                t.start()
                t.join(timeout)
                self.assertTrue(result, 'timed out waiting for bridge output')
                return result[0]

            thread = threading.Thread(
                target=clipboard.bridge,
                kwargs={
                    'displays': ((':77', 'cage-browser'),),
                    'stdin_fd': stdin_r,
                    'stdout': stdout_file,
                    'registry': registry,
                    'spawn_worker': spawn,
                    'display_exists': lambda name: display_up.get(name, False),
                    'materialize': lambda paths, _user, _session: paths,
                },
                daemon=True,
            )
            thread.start()
            try:
                hello = next_output()
                self.assertTrue(hello['hello']['available'])
                child = worker_ends[':77']

                # Text roundtrip: host -> worker -> ack, then worker -> host
                t0 = time.monotonic()
                os.write(stdin_w, (json.dumps({'text': 'host-text', 'serial': 1}) + '\n').encode())
                msg = child.recv()
                self.assertEqual(msg, {'text': 'host-text', 'serial': 1})
                child.send({'ack': 1})
                self.assertEqual(next_output(), {'ack': 1})
                child.send({'text': 'guest-text'})
                self.assertEqual(next_output(), {'text': 'guest-text', 'copy': 1})
                self.assertLess(time.monotonic() - t0, 0.5)

                # Image (PNG) roundtrip
                t0 = time.monotonic()
                os.write(stdin_w, (json.dumps({'png': 'iVBORw0KGgo=', 'serial': 2}) + '\n').encode())
                self.assertEqual(child.recv(), {'png': 'iVBORw0KGgo=', 'serial': 2})
                child.send({'ack': 2})
                self.assertEqual(next_output(), {'ack': 2})
                child.send({'png': 'R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7'})
                self.assertEqual(next_output()['png'], 'R0lGODlhAQABAIAAAAAAAP///yH5BAEAAAAALAAAAAABAAEAAAIBRAA7')
                self.assertLess(time.monotonic() - t0, 0.5)

                # File selection roundtrip
                t0 = time.monotonic()
                os.write(stdin_w, (json.dumps({'files': [str(sample_file)], 'serial': 3}) + '\n').encode())
                self.assertTrue(child.poll(1.0))
                self.assertEqual(child.recv(), {'files': [str(sample_file)], 'serial': 3})
                child.send({'ack': 3})
                self.assertEqual(next_output(), {'ack': 3})
                child.send({'clipboard_files': []})
                child.send({'files': [str(sample_file_2)], 'source': 'cage-browser'})
                self.assertTrue(child.poll(1.0))
                reseed = child.recv()
                self.assertEqual(reseed['files'], [str(sample_file_2)])
                child.send({'ack': reseed['serial']})
                published = next_output()
                self.assertEqual(published['files'], [str(sample_file_2)])
                self.assertEqual(published['source'], 'cage')
                self.assertLess(time.monotonic() - t0, 0.5)

                # Worker pipe EOF wakes bridge immediately and announces unavailable
                t0 = time.monotonic()
                display_up[':77'] = False
                alive[':77'] = False
                child.close()
                down = next_output()
                self.assertFalse(down['hello']['available'])
                self.assertLess(time.monotonic() - t0, 0.5)
            finally:
                os.close(stdin_w)
                thread.join(timeout=2)
                self.assertFalse(thread.is_alive())
                os.close(stdin_r)
                stdout_file.close()
                stdout_reader.close()

    def test_a_display_that_cannot_take_content_does_not_end_sharing(self):
        with tempfile.TemporaryDirectory() as td:
            stdin_r, stdin_w = os.pipe()
            stdout_r, stdout_w = os.pipe()
            ends = {}

            class FakeProcess:
                def is_alive(self):
                    return True
                def join(self, timeout=None):
                    pass
                def terminate(self):
                    pass

            def spawn(name, _user):
                parent, ends[name] = multiprocessing.Pipe()
                return FakeProcess(), parent

            output = os.fdopen(stdout_w, 'w', buffering=1)
            lines = queue.Queue()
            reader = os.fdopen(stdout_r, 'r', buffering=1)
            threading.Thread(target=lambda: [lines.put(json.loads(line)) for line in reader], daemon=True).start()
            thread = threading.Thread(target=clipboard.bridge, daemon=True, kwargs={
                'stdin_fd': stdin_r, 'stdout': output, 'registry': clipboard.CacheRegistry(Path(td) / 'receipts'),
                'spawn_worker': spawn, 'display_exists': lambda _name: True,
                'materialize': lambda paths, _user, _session: paths,
            })
            thread.start()
            try:
                self.assertTrue(lines.get(timeout=2)['hello']['available'])
                browser, desktop = ends[':77'], ends[':78']

                # Host content one display refuses: one error with its serial,
                # whichever display answers first, and no acknowledgement.
                for serial, first, second in ((1, browser, desktop), (2, desktop, browser)):
                    os.write(stdin_w, (json.dumps({'png': 'bm90IGEgcG5n', 'serial': serial}) + '\n').encode())
                    self.assertTrue(browser.poll(2) and desktop.poll(2))
                    browser.recv(), desktop.recv()
                    first.send({'error': 'refused', 'serial': serial})
                    second.send({'ack': serial})
                    self.assertEqual(lines.get(timeout=2), {'error': 'refused', 'serial': serial})
                os.write(stdin_w, (json.dumps({'text': 'host text', 'serial': 3}) + '\n').encode())
                for end in (browser, desktop):
                    self.assertTrue(end.poll(2))
                    self.assertEqual(end.recv(), {'text': 'host text', 'serial': 3})
                    end.send({'ack': 3})
                self.assertEqual(lines.get(timeout=2), {'ack': 3})

                # A copy the other display refuses still reaches the host.
                browser.send({'text': 'guest copy'})
                self.assertTrue(desktop.poll(2))
                desktop.send({'error': 'refused', 'serial': desktop.recv()['serial']})
                self.assertEqual(lines.get(timeout=2), {'text': 'guest copy', 'copy': 1})

                # A copy that cannot be shared has a number and no serial.
                browser.send({'error': 'too large'})
                self.assertEqual(lines.get(timeout=2), {'error': 'too large', 'copy': 2})
            finally:
                os.close(stdin_w)
                thread.join(timeout=3)
                self.assertFalse(thread.is_alive())
                os.close(stdin_r)
                output.close()


class BridgeProtocolTests(unittest.TestCase):
    """Drives bridge() with two displays that the tests play themselves."""

    def start(self, shown=(':77', ':78'), earlier=None):
        self.ends, self.alive, self.shown = {}, {}, set(shown)
        self.events = []
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        stdin_r, self.stdin_w = os.pipe()
        stdout_r, stdout_w = os.pipe()
        output = os.fdopen(stdout_w, 'w', buffering=1)
        reader = os.fdopen(stdout_r, 'r', buffering=1)
        self.lines = queue.Queue()
        threading.Thread(target=lambda: [self.lines.put(json.loads(line)) for line in reader], daemon=True).start()
        test = self

        class FakeProcess:
            def __init__(self, name):
                self.name = name
                test.alive[name] = True
            def is_alive(self):
                return test.alive[self.name]
            def join(self, timeout=None):
                pass
            def terminate(self):
                test.alive[self.name] = False
                test.events.append('end ' + self.name)

        def spawn(name, _user):
            parent, self.ends[name] = multiprocessing.Pipe()
            return FakeProcess(name), parent

        registry = clipboard.CacheRegistry(Path(directory.name) / 'receipts')
        self.retired = []
        retire = registry.retire
        registry.retire = lambda paths: (self.retired.extend(paths), retire(paths))
        collect = registry.collect
        registry.collect = lambda *arguments: (self.events.append('clean up'), collect(*arguments))[1]
        thread = threading.Thread(target=clipboard.bridge, daemon=True, kwargs={
            'stdin_fd': stdin_r, 'stdout': output, 'registry': registry, 'spawn_worker': spawn,
            'display_exists': lambda name: name in self.shown,
            'materialize': lambda paths, _user, _session: paths,
            **({'earlier': earlier} if earlier else {}),
        })
        thread.start()
        self.thread = thread

        def stop():
            self.hang_up()
            os.close(stdin_r)
            output.close()
        self.addCleanup(stop)
        return self.output()['hello']

    def hang_up(self):
        if self.stdin_w is not None:
            os.close(self.stdin_w)
            self.stdin_w = None
        self.thread.join(timeout=3)
        self.assertFalse(self.thread.is_alive())

    def host(self, **message):
        os.write(self.stdin_w, (json.dumps(message) + '\n').encode())

    def output(self):
        return self.lines.get(timeout=3)

    def quiet(self):
        with self.assertRaises(queue.Empty):
            self.lines.get(timeout=0.3)

    def given(self, name):
        self.assertTrue(self.ends[name].poll(3), name + ' is given nothing')
        return self.ends[name].recv()

    def share(self, serial, **content):
        """Host content that both displays take."""
        self.host(**content, serial=serial)
        for name in sorted(self.ends):
            self.assertEqual(self.given(name)['serial'], serial)
            self.ends[name].send({'ack': serial})
        self.assertEqual(self.output(), {'ack': serial})

    def stop_display(self, name):
        self.shown.discard(name)
        self.alive[name] = False
        self.ends[name].close()

    def restart(self, name, display=False):
        """What a display process is given when it starts again. Its display
        goes on, or starts again as well."""
        end = self.ends[name]
        if display:
            self.stop_display(name)
            time.sleep(0.2)
            self.shown.add(name)
        else:
            self.alive[name] = False
            end.close()
        deadline = time.monotonic() + 3
        while self.ends[name] is end and time.monotonic() < deadline:
            time.sleep(0.02)
        given = self.given(name)
        return given.pop('serial'), given

    def test_the_hello_names_the_features(self):
        self.assertEqual(self.start()['features'], ['refusals', 'copies', 'resume'])

    def test_a_display_that_goes_away_no_longer_holds_up_anything(self):
        self.start()
        self.share(1, text='start', seen=0)
        # Host content.
        self.host(text='host copy', serial=2, seen=0)
        self.given(':77'), self.given(':78')
        self.ends[':77'].send({'ack': 2})
        self.stop_display(':78')
        self.assertEqual(self.output(), {'ack': 2})

    def test_a_copy_for_an_older_host_does_not_wait_for_a_display_that_went_away(self):
        self.start()
        self.share(1, text='start')
        self.ends[':77'].send({'text': 'guest copy'})
        self.given(':78')
        self.quiet()
        self.stop_display(':78')
        self.assertEqual(self.output(), {'text': 'guest copy', 'copy': 1})

    def test_content_that_a_later_display_refuses_is_not_reported(self):
        self.start(shown=(':77',))
        self.host(text='refused', serial=1, seen=0)
        self.given(':77')
        self.ends[':77'].send({'error': 'refused', 'serial': 1})
        self.assertEqual(self.output(), {'error': 'refused', 'serial': 1})
        self.shown.add(':78')
        # Wake the bridge, which otherwise looks for displays once a second.
        self.ends[':77'].send({'clipboard_files': []})
        deadline = time.monotonic() + 3
        while ':78' not in self.ends and time.monotonic() < deadline:
            time.sleep(0.02)
        content = self.given(':78')
        self.assertEqual(content['text'], 'refused')
        self.ends[':78'].send({'error': 'refused', 'serial': content['serial']})
        self.quiet()

    def test_a_copy_made_before_a_display_took_host_content_goes_to_every_display(self):
        self.start()
        self.share(1, text='start', seen=0)
        self.host(text='host copy', serial=2, seen=0)
        self.given(':77'), self.given(':78')
        # :77 made its copy before it took the host content.
        self.ends[':77'].send({'text': 'guest copy'})
        self.assertEqual(self.output(), {'text': 'guest copy', 'copy': 1})
        for name in (':77', ':78'):
            again = self.given(name)
            self.assertEqual(again['text'], 'guest copy')
            self.ends[name].send({'ack': 2})
            self.ends[name].send({'ack': again['serial']})
        self.assertEqual(self.output(), {'ack': 2})

    def test_host_content_sent_before_the_newest_copy_was_seen_is_not_used(self):
        self.start()
        self.share(1, text='start', seen=0)
        # Also when the copy cannot be shared.
        for number, message in ((1, {'png': 'guest image'}), (2, {'error': 'too large'})):
            self.ends[':77'].send(message)
            self.assertEqual(self.output(), {**message, 'copy': number})
            if 'png' in message:
                given = self.given(':78')
                self.ends[':78'].send({'ack': given['serial']})
            self.host(text='older host copy', serial=number + 1, seen=number - 1)
            self.assertEqual(self.output(), {'ack': number + 1})
            self.assertFalse(self.ends[':77'].poll(0.2) or self.ends[':78'].poll(0))
        self.share(9, text='newer host copy', seen=2)

    def test_the_same_content_copied_after_one_that_cannot_be_shared_is_new(self):
        self.start()
        self.share(1, text='start', seen=0)
        self.ends[':77'].send({'error': 'too large'})
        self.assertEqual(self.output(), {'error': 'too large', 'copy': 1})
        self.ends[':77'].send({'text': 'start'})
        self.assertEqual(self.output(), {'text': 'start', 'copy': 2})

    def test_a_copy_that_cannot_be_shared_and_is_already_replaced_does_not_count(self):
        self.start()
        self.share(1, text='start', seen=0)
        self.ends[':77'].send({'text': 'guest copy'})
        self.assertEqual(self.output(), {'text': 'guest copy', 'copy': 1})
        given = self.given(':78')
        self.ends[':78'].send({'error': 'too large'})
        self.ends[':78'].send({'ack': given['serial']})
        self.quiet()
        self.share(2, text='host copy', seen=1)

    def test_an_older_host_gets_a_copy_only_if_no_host_content_replaced_it(self):
        self.start()
        self.share(1, text='start')
        self.ends[':77'].send({'files': ['/copied/file']})
        for name in (':77', ':78'):
            given = self.given(name)
            self.assertEqual(given['files'], ['/copied/file'])
        self.host(text='host copy', serial=2)
        for name in (':77', ':78'):
            self.assertEqual(self.given(name)['text'], 'host copy')
            self.ends[name].send({'ack': -1})
            self.ends[name].send({'ack': 2})
        self.assertEqual(self.output(), {'ack': 2})
        self.quiet()
        self.assertEqual(self.retired, ['/copied/file'])

    def test_resuming_replaces_nothing_and_reports_copies(self):
        self.start()
        self.host(text='shared', resume=True, fill=True, serial=1, seen=0)
        for name in (':77', ':78'):
            self.assertEqual(self.given(name), {'text': 'shared', 'resume': True, 'fill': True, 'serial': 1})
        # What a display already holds is not replaced by this message, so
        # the display does not get its copy back.
        self.ends[':77'].send({'text': 'copied meanwhile'})
        self.assertEqual(self.output(), {'text': 'copied meanwhile', 'copy': 1})
        given = self.given(':78')
        self.assertEqual((given['text'], 'resume' in given), ('copied meanwhile', False))
        self.assertFalse(self.ends[':77'].poll(0.2))
        for name in (':77', ':78'):
            self.ends[name].send({'ack': 1})
        self.assertEqual(self.output(), {'ack': 1})

    def test_a_display_process_that_starts_again_does_not_replace_a_newer_copy(self):
        for display in (False, True):
            with self.subTest(display=display):
                self.start()
                self.share(1, text='shared', seen=0)
                serial, given = self.restart(':78', display)
                self.assertEqual(given, {'text': 'shared', 'resume': True, 'fill': True})
                # A copy made before the process was ready.
                self.ends[':78'].send({'text': 'newer'})
                self.ends[':78'].send({'ack': serial})
                self.assertEqual(self.output(), {'text': 'newer', 'copy': 1})
                self.assertEqual(self.given(':77')['text'], 'newer')
                self.hang_up()

    def test_a_display_process_that_starts_again_goes_on_from_a_guest_copy(self):
        self.start()
        self.share(1, text='shared', seen=0)
        self.ends[':77'].send({'text': 'guest copy'})
        self.assertEqual(self.output(), {'text': 'guest copy', 'copy': 1})
        given = self.given(':78')
        self.ends[':78'].send({'ack': given['serial']})
        self.assertEqual(self.restart(':77')[1], {'text': 'guest copy', 'resume': True, 'fill': True})
        self.assertEqual(self.restart(':78')[1], {'text': 'guest copy', 'resume': True, 'fill': True})

    def test_a_display_that_was_emptied_is_not_filled_when_its_process_starts_again(self):
        self.start()
        self.share(1, text='password', seen=0)
        self.ends[':78'].send({'emptied': True})
        time.sleep(0.2)
        serial, given = self.restart(':78')
        self.assertEqual(given, {'text': 'password', 'resume': True})
        self.ends[':78'].send({'emptied': True})
        self.ends[':78'].send({'ack': serial})
        self.assertEqual(self.restart(':78')[1], {'text': 'password', 'resume': True})
        # Newer content belongs on every display again.
        self.host(text='newer', serial=2, seen=0)
        for name in (':77', ':78'):
            self.assertEqual(self.given(name)['text'], 'newer')
            self.ends[name].send({'ack': 2})
        self.assertEqual(self.output(), {'ack': 2})
        self.assertEqual(self.restart(':78')[1], {'text': 'newer', 'resume': True, 'fill': True})

    def test_a_display_that_had_not_taken_the_newest_content_gets_it(self):
        self.start()
        self.share(1, text='older', seen=0)
        self.host(text='newer', serial=2, seen=0)
        self.given(':77'), self.given(':78')
        self.ends[':77'].send({'ack': 2})
        # What :78 holds is the older content, and not a newer copy.
        self.assertEqual(self.restart(':78')[1], {'text': 'newer'})

    def test_copies_are_still_reported_after_one_that_cannot_be_shared_and_a_restart(self):
        self.start()
        self.share(1, text='shared', seen=0)
        self.ends[':77'].send({'error': 'too large'})
        self.assertEqual(self.output(), {'error': 'too large', 'copy': 1})
        # The other display keeps what it holds, and it is no new copy.
        self.assertEqual(self.restart(':78')[1], {'text': 'shared', 'resume': True})
        # This one reports the same copy again, which is not named again.
        serial, given = self.restart(':77')
        self.assertEqual(given, {'text': '', 'resume': True})
        self.ends[':77'].send({'error': 'too large'})
        self.ends[':77'].send({'ack': serial})
        self.quiet()
        self.restart(':77')
        self.ends[':77'].send({'text': 'newer'})
        self.assertEqual(self.output(), {'text': 'newer', 'copy': 2})
        # Another copy that cannot be shared is a new one.
        self.ends[':77'].send({'error': 'too large'})
        self.assertEqual(self.output(), {'error': 'too large', 'copy': 3})

    def test_sharing_begins_only_once_earlier_helpers_have_gone(self):
        class Earlier:
            done = False
            def gone(self):
                return self.done
        earlier = Earlier()
        self.assertFalse(self.start(earlier=earlier)['available'])
        self.assertEqual(sorted(self.ends), [':77', ':78'], 'the displays are already watched')
        self.quiet()
        earlier.done = True
        self.assertTrue(self.output()['hello']['available'])

    def test_a_connection_that_ends_while_waiting_for_an_earlier_helper_ends_at_once(self):
        class Earlier:
            done = False
            def gone(self):
                return False
        self.start(earlier=Earlier())
        started = time.monotonic()
        self.hang_up()
        self.assertLess(time.monotonic() - started, 1)

    def test_display_processes_end_before_files_are_cleaned_up(self):
        self.start()
        for name in (':77', ':78'):
            self.ends[name].send({'clipboard_files': []})
        deadline = time.monotonic() + 3
        while 'clean up' not in self.events and time.monotonic() < deadline:
            time.sleep(0.02)
        self.events.clear()
        self.hang_up()
        self.assertEqual(self.events, ['end :77', 'end :78', 'clean up'])

    def test_a_display_that_starts_after_resuming_does_not_get_compared_content(self):
        self.start(shown=(':77',))
        for serial, message in enumerate(({}, {'text': 'shared'}), start=1):
            self.host(**message, resume=True, serial=serial, seen=0)
            self.assertEqual(self.given(':77'), {**message, 'resume': True, 'serial': serial})
            self.ends[':77'].send({'ack': serial})
            self.assertEqual(self.output(), {'ack': serial})
        self.shown.add(':78')
        self.ends[':77'].send({'clipboard_files': []})
        deadline = time.monotonic() + 3
        while ':78' not in self.ends and time.monotonic() < deadline:
            time.sleep(0.02)
        self.assertEqual({key: value for key, value in self.given(':78').items() if key != 'serial'}, {'resume': True})


BOOTSTRAP = "import base64,sys,zlib; exec(compile(zlib.decompress(...), '<clipboard-bridge>', 'exec'))"


class EarlierHelperTests(unittest.TestCase):
    """Finds and ends helpers with a stand-in for /proc. No process is ended."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory()
        self.addCleanup(temporary.cleanup)
        self.proc = Path(temporary.name)
        self.time = 100.0
        self.ended = []
        self.process('self', 500, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        self.process(900, 500, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')

    def process(self, pid, start, *command, name='python3'):
        directory = self.proc / str(pid)
        directory.mkdir(exist_ok=True)
        (directory / 'cmdline').write_bytes(b''.join(part.encode() + b'\0' for part in command))
        fields = ['S', '1', '10', '10'] + ['0'] * 15 + [str(start)] + ['0'] * 30
        (directory / 'stat').write_text('%s (%s) %s\n' % (pid, name, ' '.join(fields)))

    def remove(self, pid):
        directory = self.proc / str(pid)
        for path in directory.iterdir():
            path.unlink()
        directory.rmdir()

    def previous(self):
        end = lambda pid, _helper, number: self.ended.append((pid, int(number)))
        return clipboard.EarlierHelpers(self.proc, end, lambda: self.time)

    def test_only_older_helpers_for_the_same_displays_count(self):
        # A helper of any version, and one of its display processes.
        self.process(41, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'older payload', name='python) 3 (x')
        self.process(42, 301, '/usr/bin/python3', '-c', BOOTSTRAP, 'older payload')
        self.process(43, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload', '--desktop', 'a' * 24)
        self.process(44, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload', '--import', '--session', 'x')
        self.process(45, 300, 'sudo', '-n', '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        self.process(46, 300, '/usr/bin/python3', '-c', 'print(1)', 'payload')
        self.process(47, 300, 'grep', "'<clipboard-bridge>'")
        self.process(48, 300)  # A process that has ended has no command.
        self.process(49, 501, '/usr/bin/python3', '-c', BOOTSTRAP, 'newer')
        (self.proc / '50').mkdir()
        (self.proc / 'uptime').write_text('1')
        self.assertEqual([pid for _, pid in self.previous().running()], [41, 42])
        self.process('self', 500, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload', '--desktop', 'a' * 24)
        self.assertEqual([pid for _, pid in self.previous().running()], [43])

    def test_nothing_waits_without_an_earlier_helper(self):
        previous = self.previous()
        self.assertTrue(previous.gone())
        # Outside a guest the helper does not know its own process.
        self.remove('self')
        self.process(41, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        self.assertTrue(self.previous().gone())
        self.assertEqual(self.ended, [])

    def test_a_helper_that_ends_by_itself_is_left_alone(self):
        self.process(41, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        previous = self.previous()
        self.assertFalse(previous.gone())
        self.time += 2.9
        self.assertFalse(previous.gone())
        # Another program gets its number.
        self.process(41, 600, '/usr/bin/vim')
        self.assertTrue(previous.gone())
        self.assertEqual(self.ended, [])

    def test_a_helper_that_takes_too_long_is_ended_first_the_one_that_starts_others(self):
        self.process(52, 302, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        self.process(51, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        previous = self.previous()
        self.time += 3
        self.assertFalse(previous.gone())
        self.assertFalse(previous.gone())
        self.assertEqual(self.ended, [(51, signal.SIGTERM), (52, signal.SIGTERM)])
        self.remove(51)
        self.time += 1
        self.assertFalse(previous.gone())
        self.assertEqual(self.ended[2:], [(52, signal.SIGKILL)])
        self.remove(52)
        self.assertTrue(previous.gone())

    def test_waiting_has_a_limit(self):
        self.process(41, 300, '/usr/bin/python3', '-c', BOOTSTRAP, 'payload')
        previous = self.previous()
        previous.end = lambda *_arguments: (_ for _ in ()).throw(PermissionError())
        self.time += 9.9
        for _ in range(3):
            self.assertFalse(previous.gone())
        self.time += 0.1
        self.assertTrue(previous.gone())

    def test_a_number_that_belongs_to_another_process_by_now_is_not_ended(self):
        helper = (300, [])
        sent = []
        for now, expected in ((helper, [('descriptor 41', signal.SIGTERM)]), ((301, []), []), (None, [])):
            sent.clear()
            with patch.object(clipboard.os, 'pidfd_open', lambda pid: 'descriptor %d' % pid, create=True), \
                 patch.object(clipboard.os, 'close'), \
                 patch.object(clipboard.signal, 'pidfd_send_signal', lambda *arguments: sent.append(arguments), create=True), \
                 patch.object(clipboard, 'helper_process', return_value=now):
                clipboard.end_helper(41, helper, signal.SIGTERM)
            self.assertEqual(sent, expected)


class FakeDisplay:
    """A stand-in for an X server's clipboard, and for GTK and its main loop.

    clipboard_worker() runs on it unchanged. Requests are answered later and
    in order, as over an X connection. GTK itself is not tested here.
    """
    NEW_OWNER, DESTROY, CLOSE = 'new owner', 'destroy', 'close'

    def __init__(self):
        self.owner, self.content = None, None
        self.calls, self.held_back, self.handler = queue.Queue(), None, None
        display = self

        class Error(Exception):
            pass

        class Image:
            def __init__(self, label):
                self.label, self.pixels = label, hashlib.sha256(label).digest()[:12]
            get_width = get_height = lambda self: 2
            get_rowstride = lambda self: 6
            get_n_channels = lambda self: 3
            get_pixels = lambda self: self.pixels
            def save_to_bufferv(self, *_arguments):
                # Encoded again, the same picture has other bytes.
                return True, b'encoded by GTK ' + self.label

        class Loader:
            @staticmethod
            def new_with_type(_kind):
                return Loader()
            def write(self, data):
                self.data = data
            def close(self):
                if self.data.startswith(b'damaged'):
                    raise Error()
            def get_pixbuf(self):
                return Image(self.data.rpartition(b' ')[2])

        class Clipboard:
            def connect(self, _signal, handler, *data):
                display.handler = lambda event: handler(self, event, *data)
            def get_display(self):
                return display
            def set_text(self, text, _length):
                display.set('worker', {'text': text})
            def set_image(self, image):
                display.set('worker', {'image': image})
            def request(self, reply, *data):
                display.later(lambda: reply(self, *data, None))
            def request_uris(self, reply, _data):
                display.later(lambda: reply(self, (display.content or {}).get('uris'), None))
            def request_contents(self, _atom, reply, _data):
                display.later(lambda: reply(self, types.SimpleNamespace(get_data=lambda: None), None))
            def request_targets(self, reply, _data):
                def answer():
                    names = (display.content or {}).get('targets', ['any'] if display.content else [])
                    targets = [types.SimpleNamespace(name=lambda name=name: name) for name in names]
                    reply(self, targets, len(targets) or -1, None)
                display.later(answer)
            def request_image(self, reply, _data):
                display.later(lambda: reply(self, (display.content or {}).get('image'), None))
            def request_text(self, reply, _data):
                display.later(lambda: reply(self, (display.content or {}).get('text'), None))

        self.Image = Image
        shared = Clipboard()
        self.gi = types.ModuleType('gi')
        self.gi.require_version = lambda *_arguments: None
        repository = self.gi.repository = types.ModuleType('gi.repository')
        repository.Gdk = types.SimpleNamespace(
            Display=types.SimpleNamespace(get_default=lambda: self), SELECTION_CLIPBOARD='CLIPBOARD',
            Atom=types.SimpleNamespace(intern=lambda name, _only: name),
            OwnerChange=types.SimpleNamespace(NEW_OWNER=self.NEW_OWNER))
        repository.GdkPixbuf = types.SimpleNamespace(PixbufLoader=Loader)
        repository.GLib = types.SimpleNamespace(
            Error=Error, idle_add=lambda action: self.calls.put(action), timeout_add_seconds=self.timeout)
        repository.Gtk = types.SimpleNamespace(
            init_check=lambda _arguments: None, main=self.main, main_quit=lambda: self.calls.put(None),
            Clipboard=types.SimpleNamespace(get=lambda _selection: shared))
        self.timeouts = []

    def timeout(self, _seconds, action):
        self.timeouts.append(action)

    def later(self, action):
        self.calls.put(action)

    def main(self):
        while (action := self.calls.get()) is not None:
            action()

    def notify(self, reason):
        if self.handler:
            event = types.SimpleNamespace(owner=self.owner, reason=reason)
            self.calls.put(lambda: self.handler(event))

    def set(self, owner, content):
        self.owner, self.content = owner, content
        self.notify(self.NEW_OWNER)

    def clear(self):
        """A program clears the clipboard on purpose."""
        self.owner, self.content = None, None
        self.notify(self.NEW_OWNER)

    def owner_closes(self, reason=CLOSE):
        self.owner, self.content = None, None
        self.notify(reason)


class WorkerTests(unittest.TestCase):
    """Runs clipboard_worker() on FakeDisplay. GTK itself is not tested."""

    def start(self, content=None):
        self.display = FakeDisplay()
        if content:
            self.display.owner, self.display.content = 'program', content
        sent, received = self.sent, self.received = queue.Queue(), queue.Queue()

        class Connection:
            def recv(self):
                message = received.get()
                if message is None:
                    raise EOFError
                return message
            def send(self, message):
                sent.put(message)

        class Library:
            def __getattr__(self, name):
                return lambda *_arguments: 1
        patches = [
            patch.dict(sys.modules, {'gi': self.display.gi, 'gi.repository': self.display.gi.repository}),
            patch.dict(os.environ),
            patch('ctypes.CDLL', lambda _name: Library()),
        ]
        for item in patches:
            item.start()
            self.addCleanup(item.stop)
        thread = threading.Thread(target=clipboard.clipboard_worker, args=(':78', Connection()), daemon=True)
        thread.start()

        def stop():
            received.put(None)
            thread.join(timeout=3)
            self.assertFalse(thread.is_alive())
        self.addCleanup(stop)
        self.assertEqual(self.output(), {'clipboard_files': []})

    def output(self):
        return self.sent.get(timeout=3)

    def settled(self):
        """Everything the worker sends until it has nothing left to do."""
        messages = []
        while True:
            done = threading.Event()
            self.display.later(done.set)
            self.assertTrue(done.wait(3))
            time.sleep(0.02)
            if self.display.calls.empty() and self.sent.empty():
                return messages
            while not self.sent.empty():
                message = self.sent.get()
                if 'clipboard_files' not in message:
                    messages.append(message)

    def tell(self, **message):
        self.received.put(message)
        time.sleep(0.02)
        return self.settled()

    def image(self, label):
        return base64.b64encode(b'host bytes ' + label).decode()

    def test_resuming_fills_only_an_empty_clipboard(self):
        self.start()
        self.assertEqual(self.tell(text='shared', resume=True, fill=True, serial=1), [{'ack': 1}])
        self.assertEqual((self.display.owner, self.display.content), ('worker', {'text': 'shared'}))

    def test_resuming_keeps_what_a_program_holds(self):
        content = {'text': 'shared', 'targets': ['text/html', 'UTF8_STRING']}
        self.start(content)
        self.assertEqual(self.tell(text='shared', resume=True, fill=True, serial=1), [{'ack': 1}])
        self.assertEqual((self.display.owner, self.display.content), ('program', content))

    def test_resuming_reports_a_newer_copy_and_does_not_replace_it(self):
        self.start({'text': 'newer'})
        self.assertEqual(self.tell(text='shared', resume=True, fill=True, serial=1), [{'text': 'newer'}, {'ack': 1}])
        self.assertEqual(self.display.owner, 'program')

    def test_resuming_knows_the_same_picture_in_another_encoding(self):
        self.start({'image': None})
        self.display.content = {'image': self.display.Image(b'photo')}
        self.assertEqual(self.tell(png=self.image(b'photo'), resume=True, fill=True, serial=1), [{'ack': 1}])
        self.assertEqual(self.display.owner, 'program')

    def test_resuming_does_not_put_back_what_a_program_cleared(self):
        # While sharing waits for an earlier helper, the display is watched.
        self.start({'text': 'password'})
        self.display.clear()
        self.assertEqual(self.settled(), [])
        self.assertIn({'ack': 1}, self.tell(text='password', resume=True, fill=True, serial=1))
        self.assertIsNone(self.display.content)

    def test_resuming_fills_after_the_owner_went_away(self):
        for reason in (FakeDisplay.CLOSE, FakeDisplay.DESTROY):
            with self.subTest(reason=reason):
                self.start({'text': 'shared'})
                self.display.owner_closes(reason)
                self.assertEqual(self.settled(), [])
                self.assertEqual(self.tell(text='shared', resume=True, fill=True, serial=1), [{'ack': 1}])
                self.assertEqual(self.display.content, {'text': 'shared'})

    def test_content_that_names_no_targets_is_not_taken_for_an_empty_clipboard(self):
        self.start({'text': 'newer', 'targets': []})
        self.assertEqual(self.tell(text='shared', resume=True, fill=True, serial=1), [{'text': 'newer'}, {'ack': 1}])
        self.assertEqual(self.display.owner, 'program')

    def test_the_helper_is_told_when_a_display_holds_nothing_any_more(self):
        self.start()
        # The same before anything is shared says nothing.
        self.display.clear()
        self.assertEqual(self.settled(), [])
        self.assertEqual(self.tell(text='shared', serial=1), [{'ack': 1}])
        self.display.clear()
        self.assertEqual(self.settled(), [{'emptied': True}])
        self.display.set('program', {'text': 'guest'})
        self.assertEqual(self.settled(), [{'text': 'guest'}])
        self.display.owner_closes()
        self.assertEqual(self.settled(), [{'emptied': True}])
        # Content that is neither text nor an image is not nothing.
        self.display.set('program', {'targets': ['application/x-other']})
        self.assertEqual(self.settled(), [])

    def test_only_a_display_that_is_filled_is_not_empty_after_resuming(self):
        for message, expected in (({'fill': True}, []), ({}, [{'emptied': True}])):
            with self.subTest(message=message):
                self.start()
                self.assertEqual(self.tell(text='shared', resume=True, **message, serial=1), [*expected, {'ack': 1}])
        self.start({'text': 'password'})
        self.display.clear()
        self.assertEqual(self.tell(text='password', resume=True, fill=True, serial=1), [{'emptied': True}, {'ack': 1}])

    def test_copies_are_reported_after_content_that_cannot_be_used(self):
        for message in ({'png': base64.b64encode(b'damaged').decode()}, {'files': ['/not/there']}):
            for resume in ({}, {'resume': True, 'fill': True}):
                with self.subTest(message=message, resume=resume):
                    self.start()
                    self.assertEqual([list(answer) for answer in self.tell(**message, **resume, serial=1)], [['error', 'serial']])
                    self.display.set('program', {'text': 'guest'})
                    self.assertEqual(self.settled(), [{'text': 'guest'}])

    def test_host_content_replaces_what_is_there_and_is_not_reported(self):
        self.start({'text': 'older'})
        self.assertEqual(self.tell(text='host', serial=1), [{'ack': 1}])
        self.assertEqual(self.tell(png=self.image(b'photo'), serial=2), [{'ack': 2}])
        self.assertEqual(self.display.owner, 'worker')
        self.display.set('program', {'text': 'guest'})
        self.assertEqual(self.settled(), [{'text': 'guest'}])


if __name__ == '__main__':
    unittest.main()
