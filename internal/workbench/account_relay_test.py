"""The host tools case additionally requires a privileged Linux network namespace."""
import asyncio
import os
import runpy
import select
import shutil
import socket
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch


@unittest.skipUnless(hasattr(asyncio, "start_unix_server"), "the guest relay uses Unix domain sockets")
class AccountDNSTest(unittest.IsolatedAsyncioTestCase):
    async def test_concurrent_lookups_leave_room_for_other_questions(self):
        script = Path(__file__).with_name("account-relay.py")
        received = []

        async def upstream(reader, writer):
            try:
                header = await reader.readuntil(b"\r\n\r\n")
                size = int(header.split(b"Content-Length: ")[1].split(b"\r\n", 1)[0])
                query = await reader.readexactly(size)
                received.append(query[2:])
                reply = query[:2] + b"\x81\x80" + query[4:]
                writer.write(f"HTTP/1.1 200 OK\r\nContent-Length: {size}\r\n\r\n".encode() + reply)
                await writer.drain()
            finally:
                writer.close()

        answers = asyncio.Queue()

        class Transport:
            def sendto(self, data, peer):
                answers.put_nowait((data, peer))

        with tempfile.TemporaryDirectory() as directory:
            endpoint = str(Path(directory) / "dns.sock")
            with patch.object(sys, "argv", [str(script), endpoint, "", "", "18962"]):
                relay = runpy.run_path(str(script))
            udp = relay["UDP"]()
            udp.connection_made(Transport())
            question = b"\x01\x00\x00\x01" + bytes(6) + b"\x03api\x07example\x00\x00\x01\x00\x01"
            other = question.replace(b"api", b"web")
            async with await asyncio.start_unix_server(upstream, endpoint):
                expected = []
                for i, body in enumerate([question] * 32 + [other]):
                    peer = ("127.0.0.1", 10000 + i)
                    ident = i.to_bytes(2, "big")
                    udp.datagram_received(ident + body, peer)
                    expected.append((ident + b"\x81\x80" + body[2:], peer))
                replies = [await asyncio.wait_for(answers.get(), 2) for _ in expected]
                self.assertCountEqual(received, [question, other])
                self.assertCountEqual(replies, expected)
                # A later lookup must go through the host's current authorization.
                udp.datagram_received(bytes(2) + question, expected[0][1])
                self.assertEqual(await asyncio.wait_for(answers.get(), 2), expected[0])
                self.assertCountEqual(received, [question, other, question])

    async def test_dns_survives_busy_connections_and_identifies_udp(self):
        script = Path(__file__).with_name("account-relay.py")
        received = []

        async def upstream(reader, writer):
            try:
                request = await reader.readuntil(b"\r\n\r\n")
                received.append(request.split(b"\r\n", 1)[0])
                self.assertEqual(await reader.readexactly(5), b"query")
                writer.write(b"HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nreply")
                await writer.drain()
            finally:
                writer.close()

        with tempfile.TemporaryDirectory() as directory:
            endpoint = str(Path(directory) / "dns.sock")
            with patch.object(sys, "argv", [str(script), endpoint, "", "", "18962"]):
                relay = runpy.run_path(str(script))
            while not relay["slots"].locked():
                await relay["slots"].acquire()
            async with await asyncio.start_unix_server(upstream, endpoint):
                udp = relay["UDP"]()
                done = asyncio.get_running_loop().create_future()

                class Transport:
                    def sendto(self, data, peer):
                        done.set_result(data)

                udp.connection_made(Transport())
                udp.datagram_received(b"query", ("127.0.0.1", 12345))
                self.assertEqual(await asyncio.wait_for(done, 2), b"reply")
                async with await asyncio.start_server(relay["dns_tcp"], "127.0.0.1", 0) as server:
                    reader, writer = await asyncio.open_connection(*server.sockets[0].getsockname())
                    try:
                        writer.write(b"\x00\x05query")
                        await writer.drain()
                        self.assertEqual(await asyncio.wait_for(reader.readexactly(7), 2), b"\x00\x05reply")
                    finally:
                        writer.close()
                        await writer.wait_closed()
            self.assertEqual(received, [b"POST /dns?udp=1 HTTP/1.1", b"POST /dns HTTP/1.1"])


@unittest.skipUnless(sys.platform == "linux" and os.geteuid() == 0 and shutil.which("ip"),
                     "requires Linux network namespaces and iproute2")
class AccountHostToolsTest(unittest.TestCase):
    def test_existing_account_reconnects_when_host_tools_restart(self):
        relay = Path(__file__).with_name("account-relay.py")
        with tempfile.TemporaryDirectory() as directory:
            endpoint = Path(directory) / "tools.sock"
            # The relay starts before host tools, in its own network namespace.
            command = ["unshare", "-n", "sh", "-ec", 'ip link set lo up; exec "$@"', "--",
                       sys.executable, str(relay), directory + "/unused-egress",
                       directory + "/browser.sock", str(endpoint), "18962"]
            with subprocess.Popen(command, stdin=subprocess.PIPE, stdout=subprocess.PIPE) as process:
                try:
                    self.assertTrue(select.select([process.stdout], [], [], 5)[0], "relay startup timed out")
                    self.assertTrue(process.stdout.readline().startswith(b"ready "))
                    client = ["nsenter", "-t", str(process.pid), "-n", sys.executable, "-c",
                              "import socket; s = socket.create_connection(('127.0.0.1', 18962), 3); "
                              "s.sendall(b'authenticated request'); print(s.recv(100).decode())"]
                    for response in (b"first server", b"restarted server"):
                        with socket.socket(socket.AF_UNIX) as server:
                            server.settimeout(3)
                            server.bind(str(endpoint))
                            server.listen()
                            with subprocess.Popen(client, stdout=subprocess.PIPE) as caller:
                                conn, _ = server.accept()
                                with conn, conn.makefile("rb") as request:
                                    self.assertEqual(request.read(len(b"authenticated request")),
                                                     b"authenticated request")
                                    conn.sendall(response)
                                self.assertEqual(caller.communicate(timeout=5)[0].strip(), response)
                        endpoint.unlink()
                finally:
                    process.stdin.close()
                    process.wait(timeout=5)


if __name__ == "__main__":
    unittest.main()
