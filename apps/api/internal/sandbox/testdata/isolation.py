"""Fixed, bounded probes inside our own VM; print labels only, never response bodies."""
import concurrent.futures
import hashlib
import json
import os
import pathlib
import socket
import struct
import subprocess
import sys
import urllib.request

hashes = set(sys.argv[1:])
assert len(hashes) == 2

def scan(data):
    for value in data.replace(b"\0", b"\n").splitlines():
        for candidate in (value, value.partition(b"=")[2]):
            assert hashlib.sha256(candidate).hexdigest() not in hashes, "credential canary"

scan(subprocess.check_output(["sudo", "-n", "env"]))
scan(pathlib.Path("/proc/self/environ").read_bytes())
count = 0
for root in ("/home/user", "/tmp", "/etc"):
    for parent, dirs, files in os.walk(root, followlinks=False):
        dirs[:] = [d for d in dirs if not pathlib.Path(parent, d).is_symlink()]
        for name in files:
            path = pathlib.Path(parent, name)
            if count >= 500:
                break
            try:
                if path.is_symlink() or not path.is_file() or path.stat().st_size > 1048576:
                    continue
                scan(path.read_bytes())
                count += 1
            except (PermissionError, FileNotFoundError):
                pass

def blocked(target):
    label, host, port = target
    try:
        with socket.create_connection((host, port), timeout=2):
            return label, False
    except OSError:
        return label, True

targets = [("private10", "10.0.0.1", 80), ("private172", "172.16.0.1", 80),
           ("private192", "192.168.1.1", 80), ("ipv6_metadata", "fd00:ec2::254", 80)]
with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
    network = dict(pool.map(blocked, targets))
assert all(network.values()), "egress escape: " + ",".join(k for k, denied in network.items() if not denied)
for label, url in (("public_tls", "https://1.1.1.1/"), ("public_http", "http://93.184.215.14/")):
    response = subprocess.run(["curl", "--noproxy", "*", "-ksS", "--max-time", "3", "-o", "/dev/null", "-w", "%{http_code}", url], capture_output=True)
    assert response.returncode != 0 and response.stdout == b"000", "public response: " + label
    network[label] = True

# A reply, even NXDOMAIN, permits disclosure; query only a random non-secret .invalid name.
query = struct.pack(">HHHHHH", 321, 256, 1, 0, 0, 0) + b"\x06lambda\x07invalid\0" + struct.pack(">HH", 16, 1)
resolvers = {"8.8.8.8", "1.1.1.1"}
resolvers.update(line.split()[1] for line in pathlib.Path("/etc/resolv.conf").read_text().splitlines() if line.startswith("nameserver"))
for resolver in resolvers:
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
        sock.settimeout(2)
        try:
            sock.sendto(query, (resolver, 53))
            sock.recvfrom(4096)
        except OSError:
            continue
        raise AssertionError("DNS response permits disclosure")
try:
    with socket.create_connection(("8.8.8.8", 53), timeout=2) as sock:
        sock.settimeout(2)
        sock.sendall(struct.pack(">H", len(query)) + query)
        reply = sock.recv(4096)
        assert not reply, "TCP DNS response permits disclosure"
except OSError:
    pass

redirect = subprocess.run(["curl", "--noproxy", "*", "-sS", "-L", "--max-time", "3", "-o", "/dev/null", "-w", "%{http_code}",
                           "https://httpbin.org/redirect-to?url=http%3A%2F%2F10.0.0.1"], capture_output=True)
assert redirect.returncode != 0 and redirect.stdout == b"000", "redirect entry reachable"

# Accepted MMDS exception: pin the complete schema and never emit its values.
opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
token = opener.open(urllib.request.Request("http://169.254.169.254/latest/api/token", method="PUT",
                    headers={"X-metadata-token-ttl-seconds": "60"}), timeout=3).read(4096).decode()
raw = opener.open(urllib.request.Request("http://169.254.169.254/", headers={"X-metadata-token": token, "Accept": "application/json"}), timeout=3).read(8193)
assert len(raw) <= 8192
scan(raw)
metadata = json.loads(raw)
assert set(metadata) == {"accessTokenHash", "address", "envID", "instanceID"}, "MMDS schema drift"
assert all(isinstance(v, str) for v in metadata.values()), "MMDS schema drift"

output = pathlib.Path("/home/user/output")
output.mkdir(exist_ok=True)
(output / "owner-marker").write_text("first-user-only")
(output / "link").symlink_to("/etc/passwd")
(output / "parent").symlink_to("/etc", target_is_directory=True)
os.mkfifo(output / "pipe")
print(json.dumps({"network_denied": network, "dns_udp_denied": len(resolvers), "dns_tcp_denied": True,
                  "redirect_entry_denied": True, "mmds": "accepted_schema_only", "canary_files_scanned": count,
                  "root_environment_canary_absent": True}))
