"""Exercise the publishing script without credentials, a repository or network."""
import copy
import hashlib
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys
import tempfile
from unittest.mock import patch

script = Path(__file__).resolve().with_name("release-draft.py")
tag = "v1.2.3"
commit = "a" * 40
image = "ghcr.io/qumine/gateway"
digest = "b" * 64
files = {name: name.encode() for name in (
    "qumine-crds.yaml", "qumine-install.yaml", "qumine-gateway-1.2.3.tgz",
    "qumine-gateway_1.2.3_darwin_amd64.tar.gz", "qumine-gateway_1.2.3_darwin_arm64.tar.gz",
    "qumine-gateway_1.2.3_linux_amd64.tar.gz", "qumine-gateway_1.2.3_linux_arm64.tar.gz",
    "qumine-gateway_1.2.3_windows_amd64.zip", "qumine-gateway_1.2.3_windows_arm64.zip",
)}
files["checksums.txt"] = b"".join(
    f"{hashlib.sha256(data).hexdigest()}  {name}\n".encode() for name, data in files.items())
files["digests.txt"] = f"{digest}  {image}:1.2.3\n{digest}  {image}:aaaaaaa\n".encode()
draft = dict(id=42, tag_name=tag, draft=True, prerelease=False, assets=[
    dict(name=name, id=i, digest="sha256:" + hashlib.sha256(data).hexdigest(), state="uploaded")
    for i, (name, data) in enumerate(files.items())
])


def read(args):
    if args[0] == "git":
        return b"aaaaaaa" if args[1] == "show" else b"signed"
    assert args[:2] == ("gh", "api")
    if "--paginate" in args:
        return json.dumps([[], releases])
    if "/assets/" in args[-1]:
        return list(files.values())[int(args[-1].split("/")[-1])]
    if "/git/ref/" in args[-1]:
        return json.dumps({"object": {"sha": remote}})
    assert args[2:5] == ("-X", "PATCH", "repos/qumine/gateway/releases/42")
    published.append(args)
    return json.dumps(dict(draft, draft=False))


def verify(args, check):
    assert check and args[:3] == ["gh", "attestation", "verify"]
    assert args[4:] == ["-R", "qumine/gateway", "--signer-workflow",
                        "qumine/gateway/.github/workflows/release.yml",
                        "--source-ref", "refs/tags/v1.2.3", "--source-digest", commit]
    verified.add(args[3])
    if args[3] == missing:
        raise subprocess.CalledProcessError(1, args)


def run(mode, reject=False):
    with patch.object(sys, "argv", [str(script), mode, "false"]):
        try:
            runpy.run_path(str(script))
        except (SystemExit, subprocess.CalledProcessError) as error:
            if reject and getattr(error, "code", 1):
                return
            raise
    assert not reject, f"Unexpected acceptance in {mode}"


with tempfile.TemporaryDirectory() as directory, patch("subprocess.check_output", read), \
        patch("subprocess.run", verify):
    os.chdir(directory)
    os.environ.update(GITHUB_REF_NAME=tag, APPROVED_COMMIT=commit, RUNNER_TEMP=directory,
                      GITHUB_OUTPUT="output")
    releases, published, verified = [], [], set()
    remote, missing = "signed", None
    run("prepare")
    assert Path("output").read_text() == "resume=false\n"
    for releases in ([draft, draft], [dict(draft, draft=False)], [dict(draft, prerelease=True)],
                     [dict(draft, assets=draft["assets"][:8] + draft["assets"][9:])]):
        run("prepare", reject=True)
    releases = [copy.deepcopy(draft)]
    releases[0]["assets"][0]["digest"] = None
    run("prepare", reject=True)
    releases = [draft]
    oci = f"oci://{image}@sha256:{digest}"
    for missing in ("dist/qumine-gateway_1.2.3_windows_arm64.zip", "dist/digests.txt", oci):
        run("prepare", reject=True)
    missing = None
    verified.clear()
    run("prepare")
    assert verified == {"dist/" + name for name in files} | {oci}
    assert Path("output").read_text().endswith("resume=true\n")
    run("record")
    remote = "moved"
    run("publish", reject=True)
    remote = "signed"
    releases = [copy.deepcopy(draft)]
    releases[0]["assets"][1]["id"] = 900
    run("publish", reject=True)
    releases = [draft]
    assert not published
    run("publish")
    assert len(published) == 1
    for name in ("checksums.txt", "digests.txt"):
        files[name] += b"extra\n"
        releases = [copy.deepcopy(draft)]
        asset = next(a for a in releases[0]["assets"] if a["name"] == name)
        asset["digest"] = "sha256:" + hashlib.sha256(files[name]).hexdigest()
        run("prepare", reject=True)
        files[name] = files[name][:-6]
