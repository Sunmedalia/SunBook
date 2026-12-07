#!/usr/bin/env python3
"""Build a standalone macOS/Linux archive using only Go and Python's stdlib."""

import argparse
import os
from pathlib import Path
import re
import subprocess
import tarfile
import tempfile

from release_signing import DEFAULT_SIGNING_CONFIG, load_signing_config, validate_pubkey_hex
from verify_release import verify_archive


def resolve_release_pubkeys(args, parser):
    if args.release_pubkey is not None or args.additional_release_pubkeys is not None:
        raw_primary = (args.release_pubkey or "").strip()
        raw_extra = (args.additional_release_pubkeys or "").strip()
        if not raw_primary:
            if raw_extra:
                parser.error("--additional-release-pubkeys requires --release-pubkey")
            return "", ()
        try:
            primary = validate_pubkey_hex(raw_primary, "--release-pubkey")
        except ValueError as exc:
            parser.error(str(exc))
        seen = {primary}
        extra = []
        if raw_extra:
            for item in raw_extra.split(","):
                item = item.strip()
                if not item:
                    continue
                try:
                    key = validate_pubkey_hex(item, "--additional-release-pubkeys")
                except ValueError as exc:
                    parser.error(str(exc))
                if key not in seen:
                    seen.add(key)
                    extra.append(key)
        return primary, tuple(extra)

    try:
        cfg = load_signing_config(args.signing_config)
    except ValueError as exc:
        parser.error(str(exc))
    if not cfg.signing_enabled:
        return "", ()
    return cfg.public_key_hex, cfg.additional_public_keys_hex


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="release version, e.g. v0.5.0")
    parser.add_argument("--os", choices=["darwin", "linux"], required=True)
    parser.add_argument("--arch", choices=["amd64", "arm64"], required=True)
    parser.add_argument("--output", type=Path, default=Path("dist"))
    parser.add_argument(
        "--signing-config",
        type=Path,
        default=DEFAULT_SIGNING_CONFIG,
        help="path to tracked release_signing.json public-key config",
    )
    parser.add_argument(
        "--release-pubkey",
        default=None,
        help="optional explicit 64-char hex Ed25519 public key override",
    )
    parser.add_argument(
        "--additional-release-pubkeys",
        default=None,
        help="optional comma-separated additional 64-char hex Ed25519 public keys (key rotation)",
    )
    args = parser.parse_args()
    version = args.version.removeprefix("v")
    if not re.fullmatch(r"[0-9]+\.[0-9]+\.[0-9]+", version):
        parser.error("version must be X.Y.Z or vX.Y.Z")
    release_pubkey, additional_pubkeys = resolve_release_pubkeys(args, parser)

    root = Path(__file__).resolve().parent.parent
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=True)
    name = f"sunbook_{version}_{args.os}_{args.arch}"
    archive = output / f"{name}.tar.gz"
    env = dict(os.environ, GOOS=args.os, GOARCH=args.arch, CGO_ENABLED="0")
    static_meta = f"SUNBOOK_BIN_META_V1:{version}:release:END_META"
    ldflags = (
        f"-s -w -X main.version={version} -X main.buildID=release"
        f" -X sunbook/internal/updater.embeddedReleaseMeta={static_meta}"
    )
    if release_pubkey:
        ldflags += f" -X sunbook/internal/updater.defaultReleasePublicKeyHex={release_pubkey}"
    if additional_pubkeys:
        ldflags += (
            " -X sunbook/internal/updater.defaultAdditionalReleasePublicKeysHex="
            + ",".join(additional_pubkeys)
        )
    with tempfile.TemporaryDirectory(prefix="sunbook-release-") as temp:
        binary = Path(temp) / "sunbook"
        subprocess.run([
            "go", "build", "-trimpath", "-ldflags", ldflags,
            "-o", str(binary), "./cmd/sunbook",
        ], cwd=root, env=env, check=True)
        binary.chmod(0o755)
        bin_bytes = binary.read_bytes()
        if static_meta.encode("ascii") not in bin_bytes:
            raise RuntimeError(f"built binary is missing static metadata marker {static_meta}")
        if release_pubkey and release_pubkey.encode("ascii") not in bin_bytes:
            raise RuntimeError("built binary is missing embedded primary release public key")
        for extra_key in additional_pubkeys:
            if extra_key.encode("ascii") not in bin_bytes:
                raise RuntimeError(f"built binary is missing embedded rotation key {extra_key}")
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
