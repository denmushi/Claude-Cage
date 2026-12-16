import importlib.util
from pathlib import Path
import unittest

spec = importlib.util.spec_from_file_location('bench_guest_probe', Path(__file__).with_name('bench-guest-probe.py'))
probe = importlib.util.module_from_spec(spec)
spec.loader.exec_module(probe)

BROWSER_DISPLAY = '/usr/bin/Xtigervnc :77 -geometry 2880x1800 -depth 24 -rfbport 15900 -localhost -AlwaysShared'
DESKTOP_DISPLAY = 'Xtigervnc :78 -geometry 1600x1000 -depth 24 -rfbport -1 -rfbunixpath /run/cage-desktop/vnc.sock'


class Classification(unittest.TestCase):
    def test_each_kind_of_process(self):
        for command, kind in {
            BROWSER_DISPLAY: 'display server',
            '/usr/lib/chromium/chromium --type=renderer --lang=en-US': 'browser',
            '/opt/claude-desktop/claude-desktop --type=gpu-process': 'claude desktop',
            '/usr/lib/node_modules/code-server/lib/node /usr/lib/code-server': 'editor',
            'claude --resume': 'claude code',
            '/home/cage/.local/bin/claude': 'claude code',
            '/usr/bin/python3 /usr/local/bin/cage-desktop-files': 'other',
            'sshd: cage@notty': 'other',
        }.items():
            self.assertEqual(probe.classify(command), kind, command)


class Parsing(unittest.TestCase):
    def test_cpu_ticks_survive_a_name_with_spaces_and_parentheses(self):
        line = '4126 (Web Content (x)) S 4119 4119 4119 0 -1 4194304 12834 653 69 3 11 6 0 0 20 0 1 0 1315 116703232 5089'
        self.assertEqual(probe.parse_stat(line), 17)

    def test_display_endpoints(self):
        self.assertEqual(probe.parse_display(BROWSER_DISPLAY), {'display': ':77', 'geometry': '2880x1800', 'tcp_port': 15900})
        self.assertEqual(probe.parse_display(DESKTOP_DISPLAY), {'display': ':78', 'geometry': '1600x1000', 'tcp_port': None})

    def test_bytes_sent_are_summed_over_viewers(self):
        text = (
            'ESTAB 0 0 127.0.0.1:15900 127.0.0.1:40112\n\t cubic rto:204 bytes_sent:1500 bytes_acked:1500 bytes_received:90\n'
            'ESTAB 0 0 127.0.0.1:15900 127.0.0.1:40118\n\t cubic rto:204 bytes_sent:500 bytes_acked:400\n'
        )
        self.assertEqual(probe.parse_sent(text), (2, 2000))
        self.assertEqual(probe.parse_sent(''), (0, 0))


class Summary(unittest.TestCase):
    def test_cpu_is_the_difference_between_two_snapshots(self):
        ticks = probe.TICKS
        before = {
            1: {'command': BROWSER_DISPLAY, 'ticks': 10 * ticks, 'resident': 50},
            2: {'command': '/usr/lib/chromium/chromium', 'ticks': 0, 'resident': 300},
            3: {'command': 'bash', 'ticks': 5, 'resident': 1},
        }
        after = {
            1: {'command': BROWSER_DISPLAY, 'ticks': 12 * ticks, 'resident': 60},
            2: {'command': '/usr/lib/chromium/chromium', 'ticks': 5 * ticks, 'resident': 400},
            # Started during the window: all of its time counts.
            4: {'command': '/usr/lib/chromium/chromium --type=renderer', 'ticks': ticks, 'resident': 100},
        }
        kinds, displays = probe.summarize(before, after, 10)
        self.assertEqual(kinds, [
            {'kind': 'browser', 'processes': 2, 'resident_bytes': 500, 'cpu_cores': 0.6},
            {'kind': 'display server', 'processes': 1, 'resident_bytes': 60, 'cpu_cores': 0.2},
        ])
        self.assertEqual(displays, [{'display': ':77', 'geometry': '2880x1800', 'tcp_port': 15900, 'cpu_cores': 0.2}])


if __name__ == '__main__':
    unittest.main()
