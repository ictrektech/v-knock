"""V-Knock follows the stable Knock release, with a per-server VOS revision."""
import re
import sys

NUMBER = r"(?:0|[1-9][0-9]*)"
CORE = rf"{NUMBER}\.{NUMBER}\.{NUMBER}"


def parse_app(version):
    match = re.fullmatch(rf"({CORE})-vos\.([1-9][0-9]*)", version)
    if not match:
        raise SystemExit("Expected V-Knock x.y.z-vos.N with a positive revision")
    return match[1], int(match[2])


def next_version(current, server_tag):
    base, revision = parse_app(current)
    if not re.fullmatch(rf"v{CORE}", server_tag):
        raise SystemExit("Expected a stable Knock server release tag vx.y.z")
    server = server_tag[1:]
    if tuple(map(int, server.split("."))) < tuple(map(int, base.split("."))):
        raise SystemExit(f"Knock {server} is older than V-Knock base {base}; refusing downgrade")
    return f"{server}-vos.{revision + 1 if base == server else 1}"


if __name__ == "__main__":
    print(next_version(*sys.argv[1:]))
