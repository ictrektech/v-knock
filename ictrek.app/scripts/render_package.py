"""Render and check the V-Knock pull-mode package using the two release sheets."""
import argparse
import io
import ipaddress
import json
import os
import re
import subprocess
import tarfile
from pathlib import Path
from urllib.parse import quote, urlsplit
from urllib.request import Request, urlopen

SPREADSHEET = "Htotsn3oahO1zxt73YMcaB1zn8e"
API = "https://open.feishu.cn/open-apis"
SHEETS = {
    "V_KNOCK_AMD_CPU_IMAGE": "AMD_with_mxn100",
    "V_KNOCK_ARM_CPU_IMAGE": "ARM_without_cuda",
}
BOOTSTRAP_IMAGE_KEY = "V_KNOCK_BOOTSTRAP_IMAGE"
IMAGE_TAG = re.compile(r"(?:amd|arm)_(\d+\.\d+\.\d+)-([0-9a-f]+)")
FILES = ("manifest.yml", "docker-compose.yml", "configs.yml", "routers.yml",
         "README.zh-CN.md", "README.en.md", "icon.png")
IMAGE = re.compile(r"^[\w.-]+\.[\w.-]+/[\w./-]+:[\w.-]+$")


def api(path, token="", body=None):
    headers = {"Content-Type": "application/json"} if body is not None else {}
    if token:
        headers["Authorization"] = "Bearer " + token
    request = Request(API + path, headers=headers,
                      data=json.dumps(body).encode() if body is not None else None)
    with urlopen(request, timeout=20) as response:
        result = json.load(response)
    if result.get("code") != 0:
        raise SystemExit(f"Feishu could not complete the request (code {result.get('code')})")
    return result


def release_images():
    configured = os.environ.get("FEISHU_CONFIG_FILE")
    candidates = [Path(configured).expanduser()] if configured else [
        Path.home() / ".feishu.components.json", Path.home() / ".feishu.json",
    ]
    for candidate in candidates:
        if candidate.is_file():
            credentials = json.loads(candidate.read_text())
            break
    else:
        raise SystemExit("Feishu release credentials are unavailable")
    for field in ("feishu_app_id", "feishu_app_secret"):
        if not credentials.get(field):
            raise SystemExit(f"Missing Feishu configuration field {field}")
    token = api("/auth/v3/tenant_access_token/internal", body={
        "app_id": credentials["feishu_app_id"],
        "app_secret": credentials["feishu_app_secret"],
    })["tenant_access_token"]
    sheets = api(f"/sheets/v3/spreadsheets/{SPREADSHEET}/sheets/query", token)
    ids = {s["title"]: s["sheet_id"] for s in sheets["data"]["sheets"]}
    images = {}
    for key, title in SHEETS.items():
        if title not in ids:
            raise SystemExit(f"Release sheet {title} is missing")
        data = quote(f"{ids[title]}!A1:ZZ200", safe="")
        rows = api(f"/sheets/v2/spreadsheets/{SPREADSHEET}/values/{data}", token)["data"]["valueRange"]["values"]
        columns = [i for i, value in enumerate(rows[0]) if value == "v-knock"]
        if len(columns) != 1:
            raise SystemExit(f"Expected one v-knock component column in {title}")
        index = columns[0]
        repo = rows[1][index]
        tag = next((row[index] for row in rows[3:] if len(row) > index and row[index]), None)
        if not tag:
            raise SystemExit(f"No release tag for v-knock in {title}")
        images[key] = f"{repo}:{tag}"
        print(f"{title} -> {images[key]}")
    return images


def encrypted_relay(required):
    has_config = bool(os.environ.get("FRPS_CONFIG"))
    has_key = bool(os.environ.get("KNOCK_CONFIG_KEY"))
    if not has_config and not has_key and not required:
        return b""
    if not has_config or not has_key:
        raise SystemExit("FRPS_CONFIG and KNOCK_CONFIG_KEY are required for an encrypted release")
    script = Path(__file__).resolve().with_name("seal_relay.go")
    result = subprocess.run(["go", "run", str(script)], cwd=script.parents[2],
                            stdout=subprocess.PIPE, check=True)
    envelope = result.stdout.strip()
    if not re.fullmatch(rb"v1:[A-Za-z0-9+/]+", envelope):
        raise SystemExit("Invalid encrypted relay envelope")
    return envelope


def bootstrap_image(images, version):
    """Derive the multi-architecture tag used by the host bootstrap service.

    The per-architecture images are published as "{arch}_{version}-{sha}". The
    bootstrap service has to run on every device architecture, so it references
    a manifest list that carries both images under "{version}-{sha}".
    """
    amd_repo, amd_tag = images["V_KNOCK_AMD_CPU_IMAGE"].rsplit(":", 1)
    arm_repo, arm_tag = images["V_KNOCK_ARM_CPU_IMAGE"].rsplit(":", 1)
    if amd_repo != arm_repo:
        raise SystemExit("The architecture images must share one repository")
    amd = IMAGE_TAG.fullmatch(amd_tag)
    arm = IMAGE_TAG.fullmatch(arm_tag)
    if not amd or not arm or amd.groups() != arm.groups():
        raise SystemExit(f"Unexpected image tags {amd_tag} and {arm_tag}")
    if amd.group(1) != version:
        raise SystemExit(f"The image version {amd.group(1)} does not match the package {version}")
    return f"{amd_repo}:{amd.group(1)}-{amd.group(2)}"


def build(output_dir, version, images, relay):
    source = Path(__file__).resolve().parents[1] / "src"
    image_version = version
    revision = re.fullmatch(r"(\d+\.\d+)\.([1-9]\d*)-vos\.1", version)
    if revision:
        image_version = f"{revision[1]}.{int(revision[2]) - 1}"
    elif not re.fullmatch(r"\d+\.\d+\.\d+", version):
        raise SystemExit("Invalid package version")
    if set(images) != set(SHEETS) or any(not IMAGE.fullmatch(image) for image in images.values()):
        raise SystemExit("Invalid or missing full registry image paths")
    published = dict(images)
    published[BOOTSTRAP_IMAGE_KEY] = bootstrap_image(images, image_version)
    if not IMAGE.fullmatch(published[BOOTSTRAP_IMAGE_KEY]):
        raise SystemExit("Invalid bootstrap image path")
    control_url = os.environ.get("KNOCK_BOOTSTRAP_CONTROL_URL", "")
    control_ip = os.environ.get("KNOCK_BOOTSTRAP_CONTROL_IP", "")
    if control_url:
        url = urlsplit(control_url)
        if (url.scheme != "https" or not url.hostname or url.username is not None or url.query or url.fragment
                or not re.fullmatch(r"[A-Za-z0-9.:/\[\]_-]+", control_url)):
            raise SystemExit("Invalid HTTPS bootstrap control URL")
    if control_ip:
        if not control_url or "%" in control_ip:
            raise SystemExit("A bootstrap control IP requires an HTTPS URL and an unscoped IP address")
        control_ip = str(ipaddress.ip_address(control_ip))
    files = {".env": "".join(f"{key}={image}\n" for key, image in published.items()).encode()}
    for name in FILES:
        content = (source/name).read_bytes()
        if name != "icon.png":
            content = content.replace(b"__APP_VERSION__", version.encode())
            if name == "docker-compose.yml":
                content = content.replace(b"__KNOCK_ENCRYPTED_RELAY_CONFIG__", relay)
                content = content.replace(b"__KNOCK_BOOTSTRAP_CONTROL_URL__", json.dumps(control_url).encode())
                content = content.replace(b"__KNOCK_BOOTSTRAP_CONTROL_IP__", json.dumps(control_ip).encode())
                for key, image in published.items():
                    content = content.replace(("${" + key + "}").encode(), image.encode())
                if re.search(rb"\$\{[A-Z_]+_IMAGE\}", content):
                    raise SystemExit("Unrendered compose image variables")
                if b"external: true" not in content or b"aliases: [v-knock]" not in content:
                    raise SystemExit("Missing VOS external network and app alias")
                if b"PathPrefix(`/app/com.ictrek.v-knock/`)" not in content or (
                    b"/#/app/app-drawer/com.ictrek.v-knock/remote-support" not in content
                ):
                    raise SystemExit("Invalid VOS app gateway routes")
            if name == "routers.yml" and (b"entry-point: true" not in content or b"embed: true" not in content or
                                         b"/app/com.ictrek.v-knock/" not in content):
                raise SystemExit("Invalid remote support page entry")
            if b"__APP_VERSION__" in content:
                raise SystemExit(f"Unrendered version in {name}")
        files[name] = content
    inner = io.BytesIO()
    with tarfile.open(mode="w:gz", fileobj=inner) as archive:
        for name, content in files.items():
            info = tarfile.TarInfo(name)
            info.size = len(content)
            info.mode = 0o644
            archive.addfile(info, io.BytesIO(content))
    output_dir.mkdir(parents=True, exist_ok=True)
    target = output_dir / f"v-knock_{version}_pull.tar"
    with tarfile.open(target, "w") as outer:
        info = tarfile.TarInfo("app.tar.gz")
        info.size = inner.getbuffer().nbytes
        inner.seek(0)
        outer.addfile(info, inner)
    with tarfile.open(target) as outer:
        if outer.getnames() != ["app.tar.gz"]:
            raise SystemExit("Unexpected outer archive contents")
        with tarfile.open(fileobj=outer.extractfile("app.tar.gz"), mode="r:gz") as archive:
            if set(archive.getnames()) != set(files):
                raise SystemExit("Unexpected inner archive contents")
    from check_offline import check
    inner.seek(0)
    check(inner)
    print(target)


def main():
    package = Path(__file__).resolve().parents[1]
    cli = argparse.ArgumentParser(description=__doc__)
    cli.add_argument("--output", type=Path, default=Path.home() / "dev/build/v-knock")
    cli.add_argument("--version", default=os.environ.get("PACKAGE_VERSION", (package/"VERSION").read_text().strip()))
    cli.add_argument("--dev-amd-image")
    cli.add_argument("--dev-arm-image")
    cli.add_argument("--require-encrypted-relay", action="store_true")
    args = cli.parse_args()
    if bool(args.dev_amd_image) != bool(args.dev_arm_image):
        cli.error("provide both development image locations or neither")
    images = (dict(zip(SHEETS, (args.dev_amd_image, args.dev_arm_image)))
              if args.dev_amd_image else release_images())
    build(args.output, args.version, images, encrypted_relay(args.require_encrypted_relay))


if __name__ == "__main__":
    main()
