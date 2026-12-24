#!/usr/bin/env python3
"""List the Earshot servers that announce themselves on the local network.

Usage: scripts/discover.py [--json] [--seconds N]

Needs macOS, for its dns-sd command. The format is in CONTRACT.md, "Discovery".
Anyone on the network can announce anything: use only a server you know, and
don't send a token to one only because it is listed here.
"""

import argparse
import json
import os
import re
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor

SERVICE = "_earshot._tcp"
FEATURES = {1: "transcription", 2: "end-of-turn detection"}

DNS_SD = os.environ.get("DNS_SD", "/usr/bin/dns-sd")  # a test's stand-in
FOUND = re.compile(r"^\s*[\d:.]+\s+(Add|Rmv)\s+\S+\s+-?\d+\s+\S+\s+\S+\s+(.+)$")
PLACE = re.compile(r" can be reached at (\S+?)\.?:(\d+) \(interface")
HOST = re.compile(r"[A-Za-z0-9._-]{1,253}")
PATH = re.compile(r"/|(/[A-Za-z0-9._~-]+)+")


def run(seconds, *arguments):
    """dns-sd never ends by itself, so stop it and return what it printed."""
    process = subprocess.Popen([DNS_SD, *arguments], stdin=subprocess.DEVNULL,
                               stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        output, _ = process.communicate(timeout=seconds)
        ended = True
    except subprocess.TimeoutExpired:
        process.kill()
        output, _ = process.communicate()
        ended = False
    text = output.decode("utf-8", "replace")
    if ended:
        raise OSError(f"dns-sd stopped early: {text.strip() or process.returncode}")
    return text.splitlines()


def names(lines):
    found = {}
    for line in lines:
        if match := FOUND.match(line):
            if match[1] == "Add":
                found[match[2]] = True
            else:
                found.pop(match[2], None)
    return list(found)


def pairs(line):
    """Reads the TXT record as dns-sd prints it: spaces between the strings, and
    a backslash before special characters. The first of a repeated key counts."""
    out = {}
    for text in re.findall(r"(?:\\.|[^\\\s])+", line):
        text = re.sub(r"\\(.)", r"\1", text)
        key, _, value = text.partition("=")
        out.setdefault(key.lower(), value)
    return out


def printable(text):
    return "".join(c for c in text if c.isprintable())


def server(name, lines):
    """Returns what clients can use, or None if they should skip this one."""
    place, text = None, {}
    for line in lines:
        if match := PLACE.search(line):
            place = match
        elif place and "=" in line:
            text = pairs(line)
    if not place or text.get("txtvers") != "1" or text.get("api") != "1":
        return None
    scheme, path = text.get("scheme"), text.get("path", "/")
    host, port = text.get("host") or place[1], int(place[2])
    if scheme not in ("http", "https") or not 0 < port < 65536 or len(path) > 200 \
            or not HOST.fullmatch(host) or not PATH.fullmatch(path) or ".." in path.split("/"):
        return None
    usual = {"http": 80, "https": 443}[scheme]
    features = text.get("features", "")
    known = re.fullmatch(r"[0-9]{1,19}", features) is not None
    return {
        "computer": printable(name),
        "url": f"{scheme}://{host}{'' if port == usual else f':{port}'}{path.rstrip('/')}",
        "needs_token": text.get("auth") != "none",
        "version": printable(text.get("version", "")),
        "commit": printable(text.get("commit", "")),
        "features": [label for bit, label in FEATURES.items() if int(features) & bit] if known else None,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--json", action="store_true", help="print JSON")
    parser.add_argument("--seconds", type=float, default=3, help="how long to wait for each of the two steps (default 3)")
    options = parser.parse_args()
    try:
        found = sorted(names(run(options.seconds, "-B", SERVICE, "local")))
        with ThreadPoolExecutor(max_workers=8) as pool:
            details = list(pool.map(lambda name: run(options.seconds, "-L", name, SERVICE, "local"), found))
    except OSError as error:
        sys.exit(f"can't search the local network: {error}")
    servers = []
    for name, lines in zip(found, details):
        if entry := server(name, lines):
            servers.append(entry)
        else:
            print(f"skipped {printable(name)}: no answer, or not a format this script knows", file=sys.stderr)
    if options.json:
        print(json.dumps(servers, indent=2, ensure_ascii=False))
    elif not servers:
        print(f"The search worked, but no server announces {SERVICE} on this network.\n"
              "An installed server does so only from the version with --advertise on, and once that is set.")
    for entry in [] if options.json else servers:
        features = "unknown" if entry["features"] is None else ", ".join(entry["features"]) or "none"
        print(f"{entry['computer']}\n  {entry['url']}\n  version {entry['version'] or 'unknown'}"
              f"{' (' + entry['commit'] + ')' if entry['commit'] else ''}, "
              f"{'needs a token' if entry['needs_token'] else 'no token'}\n  features: {features}")


if __name__ == "__main__":
    main()
