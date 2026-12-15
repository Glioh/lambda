import socket
import ssl
import threading
import unittest

import relay


class RelayTest(unittest.TestCase):
    def test_allowlist(self):
        hosts = ("api.workos.com", "a.r2.cloudflarestorage.com")
        for host in hosts:
            self.assertEqual(relay.authority(f"CONNECT {host}:443 HTTP/1.1", hosts), host)
        for dest in ("api.workos.com:80", "api.workos.com.invalid:443",
                     "b.r2.cloudflarestorage.com:443", "127.0.0.1:443", "api.workos.com@evil:443"):
            self.assertIsNone(relay.authority(f"CONNECT {dest} HTTP/1.1", hosts))

    def test_fragmented_sni(self):
        host = "api.workos.com"
        for name in (host, "other.invalid", None):
            out = ssl.MemoryBIO()
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_CLIENT)
            context.check_hostname = False
            client = context.wrap_bio(ssl.MemoryBIO(), out, server_hostname=name)
            with self.assertRaises(ssl.SSLWantReadError):
                client.do_handshake()
            hello = out.read()
            chunks = iter([hello[:40], hello[40:], b""])

            class Split:
                def recv(self, size):
                    return next(chunks)

            if name == host:
                self.assertEqual(relay.client_hello(Split(), host), hello)
            else:
                with self.assertRaises(ValueError):
                    relay.client_hello(Split(), host)

    def test_refuse_before_dns(self):
        with relay.socketserver.ThreadingTCPServer(("127.0.0.1", 0), relay.Relay) as server:
            server.hosts = ("api.workos.com",)
            thread = threading.Thread(target=server.handle_request)
            thread.start()
            with socket.create_connection(server.server_address, timeout=2) as sock:
                sock.sendall(b"CONNECT bad.invalid:443 HTTP/1.1\r\n\r\n")
                self.assertIn(b"403 Forbidden", sock.recv(512))
            thread.join(2)
