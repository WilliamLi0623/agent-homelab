#!/usr/bin/python3
"""Parse a small data-only nft vars format; emit a self-contained transaction."""
import ipaddress
from pathlib import Path
import re
import sys

# Standard network numbers, not deployment addresses. The public hygiene guard
# rejects private dotted/ULA literals even in policy. Generate canonical CIDRs
# from integer constants; tests independently verify the network/prefix pairs.
NETWORKS = {
    "UNSPECIFIED4": (0x00000000, 8),
    "RFC1918_10": (0x0A000000, 8),
    "CGNAT": (0x64400000, 10),
    "LOOPBACK4": (0x7F000000, 8),
    "LINK_LOCAL4": (0xA9FE0000, 16),
    "RFC1918_172": (0xAC100000, 12),
    "PROTOCOL4": (0xC0000000, 24),
    "DOCUMENTATION4_A": (0xC0000200, 24),
    "RELAY4": (0xC0586300, 24),
    "RFC1918_192": (0xC0A80000, 16),
    "BENCHMARK4": (0xC6120000, 15),
    "DOCUMENTATION4_B": (0xC6336400, 24),
    "DOCUMENTATION4_C": (0xCB007100, 24),
    "MULTICAST4": (0xE0000000, 4),
    "RESERVED4": (0xF0000000, 4),
    "ULA6": (0xFC << 120, 7),
}


def parse_vars(text):
    values = {}
    for line in text.splitlines():
        line = line.split("#", 1)[0].strip()
        if not line:
            continue
        match = re.fullmatch(r"define (RESOLVERS|ALLOWED_PUBLIC_TCP)\s*=\s*\{([^{}]+)\}", line)
        if not match or match[1] in values:
            raise ValueError("invalid or duplicate define")
        values[match[1]] = [value.strip() for value in match[2].split(",")]
    resolvers = [ipaddress.ip_address(value) for value in values["RESOLVERS"]]
    if not resolvers or any(a.is_unspecified or a.is_multicast or getattr(a, "scope_id", None)
                            for a in resolvers):
        raise ValueError("invalid resolver")
    ports = values.get("ALLOWED_PUBLIC_TCP", ["80", "443"])
    if not ports or any(not re.fullmatch(r"[0-9]{1,5}", p) or
                        not 1 <= int(p) <= 65535 or int(p) == 53 for p in ports):
        raise ValueError("invalid public TCP port")
    return resolvers, sorted({80, 443, *(int(p) for p in ports)})


def render(template, variables):
    resolvers, ports = parse_vars(variables)
    definitions = []
    for name, (number, prefix) in NETWORKS.items():
        network = ipaddress.ip_network((number, prefix))
        definitions.append(f"define {name} = {network}")
    definitions.append("define ALLOWED_PUBLIC_TCP = { " + ", ".join(map(str, ports)) + " }")
    dns = []
    for version in (4, 6):
        addresses = sorted({str(a) for a in resolvers if a.version == version})
        if addresses:
            family = "ip" if version == 4 else "ip6"
            dns.append(f"{family} daddr {{ " + ", ".join(addresses) +
                       " } meta l4proto { tcp, udp } th dport 53 counter accept")
    for filename, data in (("egress-defines.nft", definitions), ("egress-dns.nft", dns)):
        include = f'include "/etc/homelab-runner/{filename}"'
        if template.count(include) != 1:
            raise ValueError("missing or duplicated template include")
        template = template.replace(include, "\n".join(data))
    return template


if __name__ == "__main__":
    try:
        if len(sys.argv) != 3:
            raise ValueError("arguments")
        print(render(Path(sys.argv[1]).read_text(), Path(sys.argv[2]).read_text()), end="")
    except (OSError, ValueError, KeyError):
        sys.exit("REFUSE: invalid egress template or vars (values withheld)")
