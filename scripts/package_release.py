#!/usr/bin/env python3
"""Build a standalone macOS/Linux archive using only Go and Python's stdlib."""

import argparse
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

from verify_release import verify_archive


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="release version, e.g. v0.5.0")
    parser.add_argument("--os", choices=["darwin", "linux"], required=True)
    parser.add_argument("--arch", choices=["amd64", "arm64"], required=True)
    parser.add_argument("--output", type=Path, default=Path("dist"))
    parser.add_argument(
        "--release-pubkey",
        default=os.environ.get("SUNBOOK_RELEASE_PUBLIC_KEY", ""),
        help="optional 64-char hex Ed25519 public key embedded into the updater",
    )
    args = parser.parse_args()
    version = args.version.removeprefix("v")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        parser.error("version must be X.Y.Z or vX.Y.Z")
    release_pubkey = args.release_pubkey.strip().lower()
    if release_pubkey and not re.fullmatch(r"[0-9a-f]{64}", release_pubkey):
        parser.error("--release-pubkey must be a 64-character hex Ed25519 public key")

    root = Path(__file__).resolve().parent.parent
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    name = f"sunbook_{version}_{args.os}_{args.arch}"
    archive = output / f"{name}.tar.gz"
    env = dict(os.environ, GOOS=args.os, GOARCH=args.arch, CGO_ENABLED="0")
    ldflags = f"-s -w -X main.version={version} -X main.buildID=release"
    if release_pubkey:
        ldflags += f" -X sunbook/internal/updater.defaultReleasePublicKeyHex={release_pubkey}"
    with tempfile.TemporaryDirectory(prefix="sunbook-release-") as temp:
        binary = Path(temp) / "sunbook"
        subprocess.run([
            "go", "build", "-trimpath", "-ldflags", ldflags,
            "-o", str(binary), "./cmd/sunbook",
        ], cwd=root, env=env, check=True)
        binary.chmod(0o755)
        # Complete the archive before replacing a previous local build.
        staging = output / f".{name}.tar.gz.tmp"
        try:
            with tarfile.open(staging, "w:gz") as bundle:
                bundle.add(binary, arcname="sunbook")
            verify_archive(staging)
            staging.replace(archive)
        finally:
            staging.unlink(missing_ok=True)
    print(archive)


if __name__ == "__main__":
    main()
