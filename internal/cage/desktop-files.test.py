import http.client
import importlib.util
import io
import json
import os
import shlex
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import threading
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('desktop_files', Path(__file__).with_name('desktop-files.py'))
files = importlib.util.module_from_spec(spec)
spec.loader.exec_module(files)


class FileBrokerTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.delivered = []
        self.broker = files.Broker(self.temp.name, lambda request, paths: self.delivered.append((request, paths)))

    def test_original_bytes_names_and_lazy_reads(self):
        key = self.broker.start('chooser', multiple=True)['id']
        for name, data in [('视频 #+%.mp4', bytes(range(256)) * 32768), ('空文档.txt', b'')]:
            self.broker.receive(key, name, iter(lambda: stream.read(65536), b'') if (stream := io.BytesIO(data)) else [])
        self.assertEqual(self.broker.snapshot()['uploads'][0]['target'], 'desktop')
        self.broker.finish(key)
        paths = self.delivered[0][1]
        self.assertEqual(Path(paths[0]).name, '视频 #+%.mp4')
        self.assertEqual(Path(paths[0]).read_bytes(), bytes(range(256)) * 32768)
        self.assertEqual(Path(paths[1]).read_bytes(), b'')
        self.assertEqual(self.broker.snapshot()['uploads'], [])

    def test_late_cancel_keeps_files_already_delivered_to_a_chooser(self):
        key = self.broker.start('chooser')['id']
        self.broker.receive(key, 'sample.txt', [b'content'])
        self.broker.finish(key)
        # A stale dialog or lost finish response can send a late cancellation.
        self.assertEqual(self.broker.cancel(key), {'ok': True})
        self.assertEqual(len(self.delivered), 1)
        self.assertEqual(Path(self.delivered[0][1][0]).read_bytes(), b'content')

    def test_single_selection_invalid_names_and_cancel_midstream(self):
        key = self.broker.start('chooser', multiple=False)['id']
        for name in ['../secret', 'a/b', 'a\\b', '..', 'a\x00b']:
            with self.assertRaises(ValueError): self.broker.receive(key, name, [b'bad'])
        self.broker.receive(key, 'one.txt', [b'one'])
        with self.assertRaises(ValueError): self.broker.receive(key, 'two.txt', [b'two'])
        self.broker.cancel(key)
        self.assertIsNone(self.delivered[-1][1])
        key = self.broker.start('paste')['id']
        def chunks():
            yield b'partial'
            self.broker.cancel(key)
            yield b'rejected'
        with self.assertRaises(ValueError): self.broker.receive(key, 'video.mp4', chunks())
        self.assertFalse((Path(self.temp.name) / key).exists())
        with self.assertRaises(ValueError): self.broker.finish(key)

    def test_failed_delivery_cleans_batch(self):
        key = self.broker.start('drop')['id']
        self.broker.receive(key, 'video.mp4', [b'content'])
        def fail(*_): raise ValueError('target closed')
        self.broker.deliver = fail
        with self.assertRaisesRegex(ValueError, 'target closed'): self.broker.finish(key)
        self.assertFalse((Path(self.temp.name) / key).exists())

    def test_image_preparation_retains_focus_and_releases_received_bytes(self):
        context = 'a' * 32
        received = []
        def paste(paths, expected_context=None):
            received.append((Path(paths[0]).read_bytes(), expected_context))
        with patch.object(files, 'image_context', lambda: context), patch.object(files, 'paste_files', paste):
            key = self.broker.start('image')['id']
            self.broker.receive(key, 'image.png', [b'PNG fixture'])
            with self.assertRaises(ValueError):
                self.broker.finish(key)
            self.broker.finish_image(key)
            self.assertEqual(received, [(b'PNG fixture', 'a' * 32)])
            self.assertFalse((Path(self.temp.name) / key).exists())
            key = self.broker.start('image')['id']
            self.broker.receive(key, 'image.png', [b'old image'])
            context = 'b' * 32
            with self.assertRaisesRegex(ValueError, '接收位置已变化'):
                self.broker.finish_image(key)
            self.assertEqual(len(received), 1)
            self.assertFalse((Path(self.temp.name) / key).exists())

    def test_directory_selection_returns_live_directory_without_copying(self):
        project = Path(self.temp.name) / '项目 #+%'
        project.mkdir()
        (project / 'keep.txt').write_text('project data')
        key = self.broker.start('chooser', multiple=False, directory=True)['id']
        self.assertTrue(self.broker.snapshot()['uploads'][0]['directory'])
        with self.assertRaises(ValueError): self.broker.receive(key, 'file.txt', [b'wrong mode'])
        with self.assertRaises(ValueError): self.broker.choose_directory(key, str(project / 'missing'))
        with self.assertRaises(ValueError): self.broker.choose_directory(key, 'relative')
        self.broker.choose_directory(key, str(project))
        self.assertEqual(self.delivered[-1][1], [str(project)])
        self.assertEqual(self.broker.snapshot()['uploads'], [])
        self.assertEqual((project / 'keep.txt').read_text(), 'project data')
        key = self.broker.start('chooser', multiple=False, directory=True)['id']
        self.broker.cancel(key)
        self.assertIsNone(self.delivered[-1][1])
        self.assertTrue(project.is_dir())
        key = self.broker.start('chooser')['id']
        with self.assertRaises(ValueError): self.broker.choose_directory(key, str(project))

    def test_local_file_uri_and_relative_folder_become_single_use_requests(self):
        document = Path(self.temp.name) / '报告 #+%.docx'
        document.write_bytes(b'document')
        key = self.broker.open_path(document.as_uri(), 'reveal')['id']
        self.assertEqual(self.broker.snapshot()['opens'], [{'id': key}])
        # Two native windows must not launch the same action twice.
        results = []
        threads = [threading.Thread(target=lambda: results.append(self.broker.claim_open(key))) for _ in range(2)]
        for thread in threads: thread.start()
        for thread in threads: thread.join()
        self.assertEqual(sum(r.get('handled', False) for r in results), 1)
        self.assertIn({'id': key, 'path': str(document.resolve()), 'action': 'reveal'}, results)
        self.broker.complete_open(key)
        self.assertEqual(self.broker.snapshot()['opens'], [])
        self.assertEqual(self.broker.claim_open(key), {'handled': True})
        for path in ['', 'file://remote-host/etc/passwd', document.as_uri() + '?invalid', 'https://example.com']:
            with self.assertRaises((ValueError, OSError)):
                self.broker.open_path(path)

    def test_claim_open_forwards_download_metadata(self):
        document = Path(self.temp.name) / '汇报.pptx'
        document.write_bytes(b'ppt')
        class StubDownloads:
            def resolve_open(self, path):
                return {'path': '/shared/Downloads/汇报.pptx', 'download_id': '11111111-1111-1111-1111-111111111111', 'directory': True}
        broker = files.Broker(Path(self.temp.name) / 'with-dl', downloads=StubDownloads())
        key = broker.open_path(str(document), 'reveal')['id']
        claimed = broker.claim_open(key)
        self.assertEqual(claimed, {
            'id': key,
            'path': '/shared/Downloads/汇报.pptx',
            'action': 'reveal',
            'download_id': '11111111-1111-1111-1111-111111111111',
            'directory': True,
        })

    def test_portal_failure_timeout_and_close_release_requests(self):
        chooser = self.broker.start('chooser')['id']
        self.broker.complete_open(chooser)
        self.assertIn(chooser, self.broker.requests)
        self.broker.cancel(chooser)
        key = self.broker.open_path(self.temp.name, 'reveal', handle='/request/test')['id']
        self.broker.claim_open(key)
        self.broker.complete_open(key, 'permission denied')
        self.assertIsNone(self.delivered[-1][1])
        key = self.broker.open_path(self.temp.name, handle='/request/timeout')['id']
        self.broker.requests[key]['created'] -= 61
        self.assertEqual(self.broker.snapshot()['opens'], [])
        self.assertNotIn(key, self.broker.requests)
        self.assertIsNone(self.delivered[-1][1])


@unittest.skipUnless(sys.platform == 'linux' and os.environ.get('DBUS_SESSION_BUS_ADDRESS'),
                     'requires an isolated Linux D-Bus session')
class DesktopFileDBusTests(unittest.TestCase):
    def test_real_filemanager_portal_fd_and_xdg_open(self):
        import gi
        gi.require_version('Gio', '2.0')
        from gi.repository import Gio, GLib
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            document = root / 'Word 报告 #+%.docx'
            document.write_bytes(b'generated document')
            theme_file = root / 'theme-variant'
            theme_file.write_text('dark\n', encoding='utf-8')
            old_theme_env = os.environ.get('THEME_VARIANT_FILE')
            os.environ['THEME_VARIANT_FILE'] = str(theme_file)
            self.addCleanup(lambda: os.environ.__setitem__('THEME_VARIANT_FILE', old_theme_env) if old_theme_env is not None else os.environ.pop('THEME_VARIANT_FILE', None))
            broker = files.Broker(root / 'uploads')
            portal = files.Portal(broker)
            broker.deliver = portal.deliver
            threading.Thread(target=portal.run, daemon=True).start()
            client = Gio.DBusConnection.new_for_address_sync(os.environ['DBUS_SESSION_BUS_ADDRESS'],
                Gio.DBusConnectionFlags.AUTHENTICATION_CLIENT | Gio.DBusConnectionFlags.MESSAGE_BUS_CONNECTION, None, None)

            version = client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                'org.freedesktop.DBus.Properties', 'Get', GLib.Variant('(ss)', ('org.freedesktop.portal.Settings', 'version')),
                GLib.VariantType.new('(v)'), Gio.DBusCallFlags.NONE, 5000, None)
            self.assertEqual(version.unpack(), (2,))

            read_outer = client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                'org.freedesktop.portal.Settings', 'Read', GLib.Variant('(ss)', ('org.freedesktop.appearance', 'color-scheme')),
                GLib.VariantType.new('(v)'), Gio.DBusCallFlags.NONE, 5000, None)
            self.assertEqual(read_outer.get_child_value(0).get_variant().get_variant().get_uint32(), 1)

            read_one = client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                'org.freedesktop.portal.Settings', 'ReadOne', GLib.Variant('(ss)', ('org.freedesktop.appearance', 'color-scheme')),
                GLib.VariantType.new('(v)'), Gio.DBusCallFlags.NONE, 5000, None)
            self.assertEqual(read_one.unpack(), (1,))

            read_all = client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                'org.freedesktop.portal.Settings', 'ReadAll', GLib.Variant('(as)', (['org.freedesktop.*'],)),
                GLib.VariantType.new('(a{sa{sv}})'), Gio.DBusCallFlags.NONE, 5000, None)
            self.assertEqual(read_all.unpack(), ({'org.freedesktop.appearance': {'color-scheme': 1}},))

            with self.assertRaises(GLib.Error) as missing_err:
                client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                    'org.freedesktop.portal.Settings', 'Read', GLib.Variant('(ss)', ('org.freedesktop.appearance', 'unknown')),
                    GLib.VariantType.new('(v)'), Gio.DBusCallFlags.NONE, 5000, None)
            self.assertIn('org.freedesktop.portal.Error.NotFound', str(missing_err.exception))

            responses, received = [], threading.Event()
            theme_changes, theme_changed = [], threading.Event()
            def response(_connection, _sender, _path, _interface, _signal, parameters):
                responses.append(parameters.unpack())
                received.set()
            def on_setting_changed(_connection, _sender, _path, _interface, _signal, parameters):
                theme_changes.append(parameters.unpack())
                theme_changed.set()
            client.signal_subscribe(None, 'org.freedesktop.portal.Request', 'Response', None, None,
                                    Gio.DBusSignalFlags.NONE, response)
            client.signal_subscribe(None, 'org.freedesktop.portal.Settings', 'SettingChanged', None, None,
                                    Gio.DBusSignalFlags.NONE, on_setting_changed)
            client.call_sync('org.freedesktop.FileManager1', '/org/freedesktop/FileManager1',
                'org.freedesktop.FileManager1', 'ShowItems', GLib.Variant('(ass)', ([document.as_uri()], '')),
                None, Gio.DBusCallFlags.NONE, 5000, None)
            key = broker.snapshot()['opens'][0]['id']
            self.assertEqual(broker.claim_open(key)['path'], str(document))
            broker.complete_open(key)

            for failure in (False, True):
                descriptors = Gio.UnixFDList.new()
                with document.open('rb') as source:
                    index = descriptors.append(source.fileno())
                result, _ = client.call_with_unix_fd_list_sync('org.freedesktop.portal.Desktop', files.ROOT,
                    'org.freedesktop.portal.OpenURI', 'OpenDirectory',
                    GLib.Variant('(sha{sv})', ('', index, {'handle_token': GLib.Variant('s', 'reveal_' + str(failure))})),
                    GLib.VariantType.new('(o)'), Gio.DBusCallFlags.NONE, 5000, descriptors, None)
                key = broker.snapshot()['opens'][0]['id']
                request = broker.claim_open(key)
                self.assertEqual(request['path'], str(document))
                self.assertEqual(request['action'], 'reveal')
                self.assertEqual(broker.requests[key]['handle'], result.unpack()[0])
                received.clear()
                broker.complete_open(key, 'test denied' if failure else '')
                self.assertTrue(received.wait(5))
                self.assertEqual(responses[-1], (2 if failure else 0, {}))

            # Run the actual shell and Python entry points against their private
            # Unix socket. This also exercises Electron's relative `.` fallback.
            sock = root / 'files.sock'
            server = files.FileServer(str(sock), files.Handler)
            server.broker = broker
            server.portal = portal
            threading.Thread(target=server.serve_forever, daemon=True).start()
            old_runtime = os.environ.get('XDG_RUNTIME_DIR')
            os.environ['XDG_RUNTIME_DIR'] = str(root)
            try:
                guest_open = root / 'guest-open.sh'
                local_files = f"{shlex.quote(sys.executable)} {shlex.quote(str(Path(__file__).with_name('desktop-files.py').resolve()))}"
                guest_open.write_text(
                    Path(__file__).with_name('guest-open.sh').read_text(encoding='utf-8').replace('/usr/local/libexec/desktop-files', local_files),
                    encoding='utf-8',
                )
                for argument, want in ((document.as_uri(), str(document)), ('.', str(root))):
                    subprocess.run(['sh', str(guest_open), argument],
                                   cwd=root, check=True, timeout=10)
                    key = broker.snapshot()['opens'][0]['id']
                    self.assertEqual(broker.claim_open(key)['path'], want)
                    broker.complete_open(key)
                class UnixConn(http.client.HTTPConnection):
                    def connect(self):
                        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
                        self.sock.settimeout(5)
                        self.sock.connect(str(sock))
                conn = UnixConn('localhost')
                conn.request('POST', '/appearance', json.dumps({'variant': 'light'}).encode(), {'Content-Type': 'application/json'})
                self.assertEqual(conn.getresponse().status, 200)
                conn.close()
                self.assertTrue(theme_changed.wait(5))
                self.assertEqual(theme_changes[-1], ('org.freedesktop.appearance', 'color-scheme', 2))
                read_after = client.call_sync('org.freedesktop.portal.Desktop', files.ROOT,
                    'org.freedesktop.portal.Settings', 'ReadOne', GLib.Variant('(ss)', ('org.freedesktop.appearance', 'color-scheme')),
                    GLib.VariantType.new('(v)'), Gio.DBusCallFlags.NONE, 5000, None)
                self.assertEqual(read_after.unpack(), (2,))
            finally:
                if old_runtime is None:
                    os.environ.pop('XDG_RUNTIME_DIR', None)
                else:
                    os.environ['XDG_RUNTIME_DIR'] = old_runtime
                server.shutdown()
                server.server_close()
                sock.unlink(missing_ok=True)

    def test_portal_version_four_and_open_socket_resolution(self):
        import socket as sockmod
        root = Path(tempfile.mkdtemp(prefix='cage-portal-v4-'))
        self.addCleanup(shutil.rmtree, root, True)
        # Verify portal advertises FileChooser version 4 for Electron defaultPath support.
        portal_source = Path(__file__).with_name('desktop-files.py').read_text()
        self.assertIn('self.new_uint(4)', portal_source)
        self.assertIn("self.option(options, 'current_name', '') or 'download'", portal_source)
        # Verify open_socket_path prefers $XDG_RUNTIME_DIR/files.sock when present.
        sock_path = root / 'files.sock'
        srv = sockmod.socket(sockmod.AF_UNIX, sockmod.SOCK_STREAM)
        srv.bind(str(sock_path))
        srv.listen(1)
        old_runtime = os.environ.get('XDG_RUNTIME_DIR')
        try:
            os.environ['XDG_RUNTIME_DIR'] = str(root)
            self.assertEqual(files.open_socket_path(), str(sock_path))
            os.environ['XDG_RUNTIME_DIR'] = str(root / 'empty')
            self.assertEqual(files.open_socket_path(), '/run/desktop-session/files.sock')
        finally:
            srv.close()
            if old_runtime is None:
                os.environ.pop('XDG_RUNTIME_DIR', None)
            else:
                os.environ['XDG_RUNTIME_DIR'] = old_runtime


if __name__ == '__main__':
    unittest.main()
