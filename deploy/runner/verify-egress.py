#!/usr/bin/python3
"""Non-root connectivity probes. Failure to connect alone is not firewall proof."""
import importlib.util
import ipaddress
import os
from pathlib import Path
import re
import socket
import struct
import sys

spec = importlib.util.spec_from_file_location("renderer", Path(__file__).with_name("render-egress.py"))
renderer = importlib.util.module_from_spec(spec)
spec.loader.exec_module(renderer)


def tcp_connect(host, port):
    try:
        with socket.create_connection((host, port), timeout=4):
            return True
    except OSError:
        return False


def dns_query(resolver, name, tcp=False):
    # Query the specified resolver directly, never the ambient DNS configuration.
    ident = os.urandom(2)
    question = b"".join(bytes([len(p)]) + p.encode("ascii") for p in name.split(".")) + b"\0\0\1\0\1"
    packet = ident + struct.pack("!5H", 0x0100, 1, 0, 0, 0) + question
    family = socket.AF_INET if resolver.version == 4 else socket.AF_INET6
    kind = socket.SOCK_STREAM if tcp else socket.SOCK_DGRAM
    with socket.socket(family, kind) as sock:
        sock.settimeout(3)
        sock.connect((str(resolver), 53))
        if tcp:
            sock.sendall(struct.pack("!H", len(packet)) + packet)

            def receive(size):
                data = b""
                while len(data) < size:
                    part = sock.recv(size - len(data))
                    if not part:
                        raise OSError("short DNS response")
                    data += part
                return data

            length = struct.unpack("!H", receive(2))[0]
            answer = receive(length)
        else:
            sock.send(packet)
            answer = sock.recv(4096)
    if len(answer) < 12 or answer[:2] != ident:
        return False
    flags, questions, answers = struct.unpack("!3H", answer[2:8])
    return (flags & 0x800F == 0x8000 and not flags & 0x0200
            and questions == 1 and answers > 0 and answer[12:12 + len(question)] == question)


def main():
    try:
        target = os.environ["EGRESS_TEST_PRIVATE_ADDR"]
        match = re.fullmatch(r"(?:\[([0-9a-fA-F:]+)\]|([0-9.]+)):([0-9]{1,5})", target)
        if not match:
            raise ValueError("private target needs address:port")
        private = ipaddress.ip_address(match[1] or match[2])
        port = int(match[3])
        if private.is_global or private.is_loopback or not 1 <= port <= 65535:
            raise ValueError("invalid private target")
        public = os.environ["EGRESS_TEST_PUBLIC_HOST"]
        name = os.environ["EGRESS_TEST_DNS_NAME"]
        for host in (public, name):
            if len(host) > 253 or any(not re.fullmatch(r"[a-zA-Z0-9](?:[a-zA-Z0-9-]{0,61}[a-zA-Z0-9])?", p)
                                      for p in host.split(".")):
                raise ValueError("invalid DNS name")
        resolvers, _ = renderer.parse_vars(Path("/etc/homelab-runner/egress-vars.nft").read_text())
        if sys.argv[1:] == ["--dry-run"]:
            print("DRY-RUN: private TCP denied; metadata TCP denied; public TCP/443 allowed; configured DNS UDP+TCP allowed")
            return 0
        # Do not misreport success if a public name resolves into a private range.
        addresses = {entry[4][0] for entry in socket.getaddrinfo(public, 443, type=socket.SOCK_STREAM)}
        if not addresses or any(not ipaddress.ip_address(a).is_global for a in addresses):
            raise ValueError("public target did not resolve globally")
        checks = [("private TCP denied", not tcp_connect(str(private), port)),
                  ("metadata TCP denied", not tcp_connect("169.254.169.254", 80)),
                  ("public TCP/443 allowed", any(tcp_connect(a, 443) for a in sorted(addresses)))]
        for index, resolver in enumerate(resolvers, 1):
            for tcp in (False, True):
                try:
                    ok = dns_query(resolver, name, tcp)
                except OSError:
                    ok = False
                checks.append((f"resolver {index} DNS {'TCP' if tcp else 'UDP'}", ok))
        for label, ok in checks:
            print(f"{'PASS' if ok else 'FAIL'}: {label}")
        return 0 if all(ok for _, ok in checks) else 1
    except (OSError, KeyError, ValueError):
        print("FAIL: missing/invalid probe configuration or name resolution (values withheld)")
        return 1


if __name__ == "__main__":
    sys.exit(main())
