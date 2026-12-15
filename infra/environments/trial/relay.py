"""Temporary HTTPS CONNECT relay. No access logs, certificates or credentials."""
import ipaddress
import re
import select
import socket
import socketserver
import ssl
import sys
import threading


def authority(line, hosts):
    for host in hosts:
        if line in (f"CONNECT {host}:443 HTTP/1.0", f"CONNECT {host}:443 HTTP/1.1"):
            return host
    return None


def client_hello(client, host):
    # Let OpenSSL parse fragmented ClientHello records. Never terminate TLS.
    ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    names = []

    def capture(conn, name, context):
        names.append(name)
        return ssl.ALERT_DESCRIPTION_ACCESS_DENIED

    ctx.sni_callback = capture
    incoming = ssl.MemoryBIO()
    parser = ctx.wrap_bio(incoming, ssl.MemoryBIO(), server_side=True)
    data = bytearray()
    while len(data) < 32768:
        chunk = client.recv(4096)
        if not chunk:
            break
        data.extend(chunk)
        incoming.write(chunk)
        try:
            parser.do_handshake()
        except ssl.SSLWantReadError:
            continue
        except ssl.SSLError:
            if names == [host]:
                return data
        break
    raise ValueError("Unexpected TLS destination")


class Relay(socketserver.BaseRequestHandler):
    def handle(self):
        client = self.request
        client.settimeout(10)
        try:
            header = bytearray()
            while len(header) < 4096 and not header.endswith(b"\r\n\r\n"):
                chunk = client.recv(512)
                if not chunk:
                    return
                header.extend(chunk)
            host = authority(header.decode("ascii").split("\r\n")[0], self.server.hosts)
            if not host or not header.endswith(b"\r\n\r\n"):
                client.sendall(b"HTTP/1.1 403 Forbidden\r\nConnection: close\r\n\r\n")
                return
            client.sendall(b"HTTP/1.1 200 Connection Established\r\n\r\n")
            hello = client_hello(client, host)
            address = socket.gethostbyname(host)
            if not ipaddress.ip_address(address).is_global:
                return
            with socket.create_connection((address, 443), timeout=10) as upstream:
                upstream.sendall(hello)
                while True:
                    ready, _, _ = select.select([client, upstream], [], [], 90)
                    if not ready:
                        return
                    for src in ready:
                        data = src.recv(65536)
                        if not data:
                            return
                        (upstream if src is client else client).sendall(data)
        except (ValueError, OSError):
            return


def check(server):
    for host in (*server.hosts, "example.invalid", "api.workos.com.invalid", "169.254.169.254"):
        with socket.create_connection(("127.0.0.1", server.server_address[1]), timeout=12) as conn:
            conn.sendall(f"CONNECT {host}:443 HTTP/1.1\r\n\r\n".encode())
            status = conn.recv(512).split()[1]
            if host not in server.hosts:
                if status != b"403":
                    raise RuntimeError("Deny check failed")
                continue
            if status != b"200":
                raise RuntimeError("Allow check failed")
            with ssl.create_default_context().wrap_socket(conn, server_hostname=host) as tls:
                tls.sendall(f"HEAD / HTTP/1.1\r\nHost: {host}\r\nConnection: close\r\n\r\n".encode())
                if not tls.recv(512).startswith(b"HTTP/"):
                    raise RuntimeError("No HTTPS response")


if __name__ == "__main__":
    account = sys.argv[1]
    if not re.fullmatch("[a-f0-9]{32}", account):
        raise ValueError("Invalid R2 account")
    with socketserver.ThreadingTCPServer(("0.0.0.0", 3128), Relay) as server:
        server.hosts = ("api.workos.com", account + ".r2.cloudflarestorage.com")
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        check(server)
        print("RELAY_CHECK_OK TLS=2 DENIED=3", flush=True)
        thread.join()
