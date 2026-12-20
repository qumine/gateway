#!/bin/sh
# Check the gateway against vanilla's packet reports (available from 1.21).
# Usage: hack/hold-packets.sh [--latest] [work dir]
# Requires curl, python3, go and Docker or QUMINE_REPORT_JAVA (Java 25).
set -eu
latest=false
if [ "${1:-}" = --latest ]; then
  latest=true
  shift
fi
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [--latest] [work dir]" >&2
  exit 2
fi
work=${1:-${TMPDIR:-/tmp}/qumine-hold-packets}
mkdir -p "$work"
work=$(cd "$work" && pwd)
cd "$(dirname "$0")/.."

python3 - "$work" "$latest" <<'EOF'
import hashlib, io, json, os, re, struct, subprocess, sys, tempfile, zipfile
from pathlib import Path

work = Path(sys.argv[1])
latest = sys.argv[2] == "true"
image = os.environ.get("JAVA_IMAGE", "eclipse-temurin:25-jre")

def download(path, url, sha1=None):
    if sha1 and path.is_file() and hashlib.sha1(path.read_bytes()).hexdigest() == sha1:
        return
    tmp = path.with_suffix(".tmp")
    subprocess.run(["curl", "-fsSL", "--retry", "3", "--max-time", "180", url, "-o", tmp], check=True)
    if sha1 and hashlib.sha1(tmp.read_bytes()).hexdigest() != sha1:
        sys.exit(f"SHA-1 mismatch for {path}")
    tmp.replace(path)

def class_fields(data):
    """Read instance field names and types from a Java class file."""
    n = struct.unpack(">H", data[8:10])[0]
    pool, i, k = {}, 10, 1
    while k < n:
        tag = data[i]
        if tag == 1:
            ln = struct.unpack(">H", data[i + 1:i + 3])[0]
            pool[k] = data[i + 3:i + 3 + ln].decode("utf-8", "replace")
            i += 3 + ln
        elif tag in (7, 8, 16, 19, 20):
            i += 3
        elif tag == 15:
            i += 4
        elif tag in (3, 4, 9, 10, 11, 12, 17, 18):
            i += 5
        elif tag in (5, 6):
            i += 9
            k += 1
        else:
            raise ValueError(f"constant pool tag {tag}")
        k += 1
    i += 6
    i += 2 + 2 * struct.unpack(">H", data[i:i + 2])[0]  # interfaces
    out = []
    count = struct.unpack(">H", data[i:i + 2])[0]
    i += 2
    for _ in range(count):
        flags, name, desc, attrs = struct.unpack(">HHHH", data[i:i + 8])
        i += 8
        for _ in range(attrs):
            i += 6 + struct.unpack(">I", data[i + 2:i + 6])[0]
        if not flags & 0x0008:  # not static
            kind = pool[desc]
            if kind.startswith("L"):
                kind = kind[1:-1].split("/")[-1]
            else:
                kind = {"I": "int", "B": "byte", "Z": "boolean"}.get(kind, kind)
            out.append(f"{pool[name]}:{kind}")
    return out

def packet_fields(jar, mappings, *names):
    # Since 26.1 the classes themselves use the published names.
    classes = ["net.minecraft.network.protocol." + name for name in names]
    for name in classes:
        path = name.replace(".", "/") + ".class"
        if path in jar.namelist():
            return class_fields(jar.read(path))
    if not mappings:
        sys.exit(f"Missing packet class {classes}")
    fields, inside = [], False
    for line in mappings:
        if line.startswith("#"):
            continue
        if not line.startswith("    "):
            if inside:
                return fields
            inside = line.partition(" -> ")[0] in classes
        elif inside and "(" not in line and " -> " in line and not line.split()[1].isupper():
            kind, field = line.split()[:2]
            fields.append(f"{field}:{kind.split('.')[-1]}")
    if not inside:
        sys.exit(f"Missing packet mapping {classes}")
    return fields

def report(version):
    vid = version["id"]
    if not re.fullmatch(r"[0-9]+(?:[.][0-9]+)+", vid):
        sys.exit(f"Unexpected Minecraft release name: {vid}")
    src, gen = work / "dl" / vid, work / "gen" / vid
    src.mkdir(parents=True, exist_ok=True)
    gen.mkdir(parents=True, exist_ok=True)
    download(src / "version.json", version["url"], version["sha1"])
    files = json.loads((src / "version.json").read_text())["downloads"]
    server = files["server"]
    download(src / "server.jar", server["url"], server["sha1"])
    packets = gen / "reports/packets.json"
    stamp = gen / "server.sha1"
    if not packets.exists() or not stamp.exists() or stamp.read_text() != server["sha1"]:
        log = gen / "generator.log"
        # The bundler unpacks libraries in its working directory. Keep them
        # out of the checkout and separate across game versions.
        with tempfile.TemporaryDirectory() as tmp, log.open("w") as output:
            if java := os.environ.get("QUMINE_REPORT_JAVA"):
                cmd, jar, dest = [java], src / "server.jar", gen
            else:
                cmd = ["docker", "run", "--rm", "--network", "none", "--workdir", "/tmp",
                       "-v", f"{src}:/in:ro", "-v", f"{gen}:/gen", "--entrypoint", "java", image]
                jar, dest = "/in/server.jar", "/gen"
            cmd.extend(["-DbundlerMainClass=net.minecraft.data.Main", "-jar", jar,
                        "--reports", "--output", dest])
            result = subprocess.run(cmd, cwd=tmp, stdout=output, stderr=subprocess.STDOUT)
        if result.returncode or not packets.exists():
            print("\n".join(log.read_text(errors="replace").splitlines()[-30:]), file=sys.stderr)
            sys.exit(f"{vid}: report generation failed (exit {result.returncode}), see {log}")
        stamp.write_text(server["sha1"])

    mappings = None
    if "server_mappings" in files:
        desc = files["server_mappings"]
        download(src / "server_mappings.txt", desc["url"], desc["sha1"])
        mappings = (src / "server_mappings.txt").read_text().splitlines()
    with zipfile.ZipFile(src / "server.jar") as outer:
        protocol = json.loads(outer.read("version.json"))["protocol_version"]
        inner = next(n for n in outer.namelist() if n.startswith("META-INF/versions/") and n.endswith(".jar"))
        with zipfile.ZipFile(io.BytesIO(outer.read(inner))) as jar:
            intention = packet_fields(jar, mappings, "handshake.ClientIntentionPacket")
            hello = packet_fields(jar, mappings, "login.ServerboundHelloPacket")
            ack = packet_fields(jar, mappings, "login.ServerboundLoginAcknowledgedPacket")
            login = packet_fields(jar, mappings, "login.ClientboundLoginFinishedPacket", "login.ClientboundGameProfilePacket")
            transfer = packet_fields(jar, mappings, "common.ClientboundTransferPacket")
    ids = {f"{phase}/{direction}/{name.removeprefix('minecraft:')}": packet["protocol_id"]
           for phase, sides in json.loads(packets.read_text()).items()
           for direction, packets_by_name in sides.items()
           for name, packet in packets_by_name.items() if phase in ("handshake", "login", "status", "configuration")}
    # Login Success was renamed in 1.21.2.
    if "login/clientbound/game_profile" in ids:
        ids["login/clientbound/login_finished"] = ids.pop("login/clientbound/game_profile")
    print(f"{vid} (protocol {protocol})  Login Success {login}  Transfer {ids.get('configuration/clientbound/transfer')} {transfer}", flush=True)
    return dict(version=vid, protocol=protocol, ids=ids, intention=intention, hello=hello,
                ack=ack, login=login, transfer=transfer)

manifest = work / "manifest.json"
download(manifest, "https://piston-meta.mojang.com/mc/game/version_manifest_v2.json")
versions = []
for version in json.loads(manifest.read_text())["versions"]:
    if version["type"] == "release":
        versions.append(version)
        if latest or version["id"] == "1.21":
            break
if not versions or (not latest and versions[-1]["id"] != "1.21"):
    sys.exit("Could not find the requested releases in Mojang's manifest")
(work / "hold.json").write_text(json.dumps([report(v) for v in reversed(versions)]))
EOF

QUMINE_HOLD_REPORTS="$work/hold.json" go test -tags holdreports -count=1 -run '^TestHoldReports$' ./minecraft
