#!/usr/bin/env python3
"""Build a standalone macOS/Linux (.tar.gz) or Windows (.zip) archive using only Go and Python's stdlib."""

import argparse
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile
import zipfile

from verify_release import verify_archive

DETERMINISTIC_ZIP_TIME = (2026, 1, 1, 0, 0, 0)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="release version, e.g. v0.5.5")
    parser.add_argument("--os", choices=["darwin", "linux", "windows"], required=True)
    parser.add_argument("--arch", choices=["amd64", "arm64"], required=True)
    parser.add_argument("--output", type=Path, default=Path("dist"))
    args = parser.parse_args()
    version = args.version.removeprefix("v")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        parser.error("version must be X.Y.Z or vX.Y.Z")

    root = Path(__file__).resolve().parent.parent
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    name = f"sunbook_{version}_{args.os}_{args.arch}"
    is_windows = args.os == "windows"
    ext = ".zip" if is_windows else ".tar.gz"
    bin_name = "sunbook.exe" if is_windows else "sunbook"
    archive = output / f"{name}{ext}"

    build_env = dict(os.environ, GOOS=args.os, GOARCH=args.arch, CGO_ENABLED="0")
    syso_path = root / "cmd" / "sunbook" / f"rsrc_windows_{args.arch}.syso"

    with tempfile.TemporaryDirectory(prefix="sunbook-release-") as temp:
        binary = Path(temp) / bin_name
        try:
            if is_windows:
                subprocess.run([
                    "go", "run", "./cmd/winres",
                    "--version", version,
                    "--arch", args.arch,
                    "--out", str(syso_path),
                ], cwd=root, check=True)
            subprocess.run([
                "go", "build", "-trimpath", "-ldflags", f"-s -w -X main.version={version} -X main.buildID=release",
                "-o", str(binary), "./cmd/sunbook",
            ], cwd=root, env=build_env, check=True)
        finally:
            if is_windows:
                syso_path.unlink(missing_ok=True)

        if not is_windows:
            binary.chmod(0o755)

        # Complete and verify the archive before replacing a previous local build.
        staging = output / f".{name}{ext}.tmp"
        try:
            if is_windows:
                with zipfile.ZipFile(staging, "w", compression=zipfile.ZIP_DEFLATED) as bundle:
                    info = zipfile.ZipInfo(filename=bin_name, date_time=DETERMINISTIC_ZIP_TIME)
                    info.compress_type = zipfile.ZIP_DEFLATED
                    info.create_system = 3  # Unix permissions metadata for deterministic zip
                    info.external_attr = 0o100755 << 16
                    bundle.writestr(info, binary.read_bytes())
            else:
                with tarfile.open(staging, "w:gz") as bundle:
                    bundle.add(binary, arcname=bin_name)
            verify_archive(staging, expected_arch=args.arch)
            staging.replace(archive)
        finally:
            staging.unlink(missing_ok=True)
    print(archive)


if __name__ == "__main__":
    main()
