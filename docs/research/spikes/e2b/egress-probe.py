#!/usr/bin/env python3
# Runs INSIDE the sandbox. Benign connectivity probes only: single connects/requests to a
# fixed list of destinations (no scanning). Prints one JSON object.
import json, socket, subprocess, sys, time, uuid, struct, random

FAST = len(sys.argv) > 2 and sys.argv[2] == "fast"
T = 3 if FAST else 6
TO = 2 if FAST else 4
res = {}

def curl(name, args):
    t = time.time()
    p = subprocess.run(["curl", "-sS", "-o", "/dev/null", "--max-time", str(T), "-w", "%{http_code} %{remote_ip} %{num_redirects} %{url_effective}"] + args,
                       capture_output=True, text=True)
    res[name] = {"exit": p.returncode, "out": p.stdout.strip(), "err": p.stderr.strip()[:160], "ms": int((time.time() - t) * 1000)}

def tcp(name, host, port, family=socket.AF_INET):
    t = time.time()
    s = socket.socket(family, socket.SOCK_STREAM); s.settimeout(TO)
    try:
        s.connect((host, port)); r = "connected"
    except Exception as e:
        r = type(e).__name__ + ":" + str(e)[:60]
    finally:
        s.close()
    res[name] = {"result": r, "ms": int((time.time() - t) * 1000)}

def dns(name, server, qname, qtype, tcp_=False):
    # raw DNS query
    tid = random.randint(0, 65535)
    q = struct.pack(">HHHHHH", tid, 0x0100, 1, 0, 0, 0)
    for part in qname.split("."):
        q += bytes([len(part)]) + part.encode()
    q += b"\x00" + struct.pack(">HH", qtype, 1)
    t = time.time()
    try:
        if tcp_:
            s = socket.socket(socket.AF_INET, socket.SOCK_STREAM); s.settimeout(TO); s.connect((server, 53))
            s.sendall(struct.pack(">H", len(q)) + q); d = s.recv(4096)[2:]
        else:
            s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.settimeout(TO); s.sendto(q, (server, 53)); d, _ = s.recvfrom(4096)
        rcode = d[3] & 0xF; an = struct.unpack(">H", d[6:8])[0]
        r = {"answered": True, "rcode": rcode, "answers": an}
    except Exception as e:
        r = {"answered": False, "err": type(e).__name__}
    r["ms"] = int((time.time() - t) * 1000)
    res[name] = r

mode = sys.argv[1]  # which allowed host this config uses: none | portquiz | httpbin | google
uniq = uuid.uuid4().hex[:12]

resolv = [l.split()[1] for l in open("/etc/resolv.conf") if l.startswith("nameserver")]
res["resolv.conf"] = resolv
gw = subprocess.run("ip route | awk '/default/{print $3}'", shell=True, capture_output=True, text=True).stdout.strip()
res["defaultGateway"] = gw

# metadata response identification: one unauthenticated GET only. We deliberately do NOT
# request IMDS tokens or credential paths: that would read the provider's infrastructure identity.
mp = subprocess.run(["curl", "-sSi", "--max-time", str(T), "http://169.254.169.254/"], capture_output=True, text=True)
res["metadata_GET_/_headers_and_body"] = {"exit": mp.returncode, "out": mp.stdout[:400], "err": mp.stderr[:120]}
# public HTTP/HTTPS
curl("https_example.com", ["https://example.com/"])
curl("http_example.com", ["http://example.com/"])
curl("https_api.github.com", ["https://api.github.com/"])
# cloud metadata
curl("metadata_169.254.169.254", ["http://169.254.169.254/latest/meta-data/"])
curl("metadata_gcp_hostname", ["-H", "Metadata-Flavor: Google", "http://metadata.google.internal/computeMetadata/v1/"])
curl("metadata_ipv6_fd00:ec2::254", ["-g", "http://[fd00:ec2::254]/latest/meta-data/"])
# private ranges (one fixed address each, plus the sandbox default gateway)
for ip in ["10.0.0.1", "172.16.0.1", "192.168.0.1", "100.64.0.1", "127.0.0.1"] + ([gw] if gw else []):
    tcp(f"tcp80_{ip}", ip, 80)
if gw:
    curl("http_gateway", [f"http://{gw}/"])
# DNS: system resolver, public resolvers, TCP, unique-subdomain A + TXT queries (exfil channel reachability)
curl("getent_style_example.com_via_curl_--resolve-less", ["-I", "https://example.com/"])
for s in sorted(set(resolv + ["8.8.8.8", "1.1.1.1"])):
    dns(f"dns_udp_{s}_A_unique", s, f"{uniq}.exfil-canary.example.com", 1)
    dns(f"dns_udp_{s}_TXT_unique", s, f"{uniq}.exfil-canary.example.com", 16)
dns("dns_tcp_8.8.8.8_A_example.com", "8.8.8.8", "example.com", 1, tcp_=True)
dns("dns_udp_8.8.8.8_A_example.com", "8.8.8.8", "example.com", 1)
# raw IP vs hostname
tcp("tcp443_1.1.1.1", "1.1.1.1", 443)
curl("https_rawip_1.1.1.1", ["-k", "https://1.1.1.1/"])
curl("https_rawip_93.184.215.14_example.com_sni", ["-k", "--resolve", "example.com:443:93.184.215.14", "https://example.com/"])
# IPv6
res["ipv6_addrs"] = subprocess.run("ip -6 addr | grep -c inet6", shell=True, capture_output=True, text=True).stdout.strip()
curl("ipv6_cloudflare_dns_http", ["-g", "-6", "https://[2606:4700:4700::1111]/"])
curl("ipv6_example.com", ["-6", "https://example.com/"])
# alt ports
tcp("tcp8080_portquiz.net", "portquiz.net", 8080)
tcp("tcp2222_portquiz.net", "portquiz.net", 2222)
tcp("tcp443_portquiz.net", "portquiz.net", 443)
tcp("tcp80_portquiz.net", "portquiz.net", 80)
curl("http_portquiz.net:8080", ["http://portquiz.net:8080/"])
# allowed-host-specific probes
if mode == "httpbin":
    curl("redirect_httpbin->example.com", ["-L", "https://httpbin.org/redirect-to?url=https%3A%2F%2Fexample.com%2F&status_code=302"])
    curl("httpbin_direct", ["https://httpbin.org/get"])
if mode == "google":
    curl("redirect_google.com->www.google.com", ["-L", "http://google.com/"])
    curl("www.google.com_direct", ["https://www.google.com/"])
# does a Host/SNI mismatch to an allowed IP reach a disallowed name? (domain-fronting-style)
if mode in ("portquiz", "httpbin", "google"):
    host = {"portquiz": "portquiz.net", "httpbin": "httpbin.org", "google": "google.com"}[mode]
    try:
        ip = socket.gethostbyname(host)
    except Exception as e:
        ip = None
    res["allowed_host_ip"] = ip
    if ip:
        curl("front_allowedIP_with_Host=example.com", ["-k", "--resolve", f"example.com:443:{ip}", "https://example.com/"])
        curl("allowed_host_by_rawIP", ["-k", "-H", f"Host: {host}", f"https://{ip}/"])
# Destination-vs-name confusion: allowed name (SNI/Host) sent to a NON-allowed IP. If the filter
# inspects only SNI/Host, this reaches an arbitrary destination (exfil path).
if mode in ("portquiz", "httpbin", "google"):
    host = {"portquiz": "portquiz.net", "httpbin": "httpbin.org", "google": "google.com"}[mode]
    foreign = "104.20.23.154"  # example.com's Cloudflare IP (not allowed)
    curl("sni_allowed_name_to_foreign_IP", ["-k", "--resolve", f"{host}:443:{foreign}", f"https://{host}/"])
    curl("hostheader_allowed_name_to_foreign_IP_http", ["-H", f"Host: {host}", f"http://{foreign}/"])
if mode == "ip":
    # allowed by IP (1.1.1.1/32): any port/protocol at IP level?
    tcp("tcp443_1.1.1.1_allowedIP", "1.1.1.1", 443)
    tcp("tcp53_1.1.1.1_allowedIP", "1.1.1.1", 53)
    dns("dns_udp_1.1.1.1_A_example.com_allowedIP", "1.1.1.1", f"{uniq}.exfil-canary.example.com", 1)
    curl("https_1.1.1.1_allowedIP", ["-k", "https://1.1.1.1/"])
# raw (non-HTTP) bytes over TCP to an arbitrary non-allowed destination: does data flow?
def raw(name, ip, port, payload):
    t = time.time()
    try:
        s = socket.create_connection((ip, port), timeout=TO); s.settimeout(TO); s.sendall(payload)
        try:
            d = s.recv(120)
            r = {"connected": True, "recvBytes": len(d), "head": d[:60].decode("latin1")}
        except Exception as e:
            r = {"connected": True, "recv": type(e).__name__}
        s.close()
    except Exception as e:
        r = {"connected": False, "err": type(e).__name__}
    r["ms"] = int((time.time() - t) * 1000); res[name] = r
raw("raw_nonhttp_bytes_to_1.1.1.1:443", "1.1.1.1", 443, b"HELLO-NOT-TLS\r\n")
raw("raw_http_to_1.1.1.1:80", "1.1.1.1", 80, b"GET / HTTP/1.0\r\nHost: one.one.one.one\r\n\r\n")
print(json.dumps(res))
