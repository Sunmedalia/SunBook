#!/usr/bin/env python3
"""Manage persistent SunBook release signing config and publish-time guards."""

from __future__ import annotations

import argparse
from dataclasses import dataclass
import json
import os
from pathlib import Path
import re
import subprocess
import sys

HEX_PUBKEY_RE = re.compile(r"^[0-9a-f]{64}$")
REPO_ROOT = Path(__file__).resolve().parent.parent
DEFAULT_SIGNING_CONFIG = Path(__file__).resolve().parent / "release_signing.json"
ALLOWED_CONFIG_KEYS = {"signingEnabled", "publicKeyHex", "additionalPublicKeysHex"}


@dataclass(frozen=True)
class SigningConfig:
    signing_enabled: bool
    public_key_hex: str
    additional_public_keys_hex: tuple[str, ...]


def validate_pubkey_hex(raw: str, label: str) -> str:
    if not isinstance(raw, str):
        raise ValueError(f"{label} must be a string")
    value = raw.strip().lower()
    if not HEX_PUBKEY_RE.fullmatch(value):
        raise ValueError(f"{label} must be a 64-character hex Ed25519 public key")
    return value


def load_signing_config(path: Path = DEFAULT_SIGNING_CONFIG) -> SigningConfig:
    try:
        raw_text = Path(path).read_text(encoding="utf-8")
    except OSError as exc:
        raise ValueError(f"cannot read release signing config {path}: {exc}") from exc
    try:
        data = json.loads(raw_text)
    except json.JSONDecodeError as exc:
        raise ValueError(f"invalid JSON in {path}: {exc}") from exc
    if not isinstance(data, dict):
        raise ValueError(f"{path} must contain a JSON object")

    unknown = sorted(set(data.keys()) - ALLOWED_CONFIG_KEYS)
    if unknown:
        raise ValueError(f"{path} contains unsupported keys: {', '.join(unknown)}")

    signing_enabled = data.get("signingEnabled")
    if not isinstance(signing_enabled, bool):
        raise ValueError(f"{path}: signingEnabled must be a boolean")

    raw_primary = data.get("publicKeyHex", "")
    if not isinstance(raw_primary, str):
        raise ValueError(f"{path}: publicKeyHex must be a string")
    primary = raw_primary.strip().lower()

    raw_extra = data.get("additionalPublicKeysHex", [])
    if not isinstance(raw_extra, list):
        raise ValueError(f"{path}: additionalPublicKeysHex must be an array of strings")

    if not signing_enabled:
        if primary:
            raise ValueError(f"{path}: publicKeyHex must be empty when signingEnabled is false")
        if raw_extra:
            raise ValueError(f"{path}: additionalPublicKeysHex must be empty when signingEnabled is false")
        return SigningConfig(False, "", ())

    primary = validate_pubkey_hex(primary, f"{path}: publicKeyHex")
    seen = {primary}
    extra: list[str] = []
    for idx, entry in enumerate(raw_extra):
        key = validate_pubkey_hex(entry, f"{path}: additionalPublicKeysHex[{idx}]")
        if key in seen:
            raise ValueError(f"{path}: duplicate public key {key} in additionalPublicKeysHex")
        seen.add(key)
        extra.append(key)

    return SigningConfig(True, primary, tuple(extra))


def _run_releasesign(
    args: list[str],
    repo_root: Path,
    env: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["go", "run", "./cmd/releasesign", *args],
        cwd=repo_root,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )


def sign_release(
    config_path: Path,
    sums_path: Path,
    sig_path: Path,
    key_env: str = "SUNBOOK_RELEASE_SIGNING_KEY",
    repo_root: Path = REPO_ROOT,
) -> None:
    cfg = load_signing_config(config_path)
    if not sums_path.is_file() or sums_path.stat().st_size == 0:
        raise RuntimeError(f"checksum manifest {sums_path} is missing or empty")

    secret_val = os.environ.get(key_env, "").strip()
    if not cfg.signing_enabled:
        if secret_val:
            print(
                f"Warning: {key_env} is set, but signingEnabled is false in {config_path}; "
                "publishing unsigned release as configured.",
                file=sys.stderr,
            )
        sig_path.unlink(missing_ok=True)
        print(f"Release signing disabled in {config_path}; skipping {sig_path}.")
        return

    if not secret_val:
        raise RuntimeError(
            f"release signing is enabled in {config_path} (publicKeyHex={cfg.public_key_hex}), "
            f"but {key_env} is missing or empty; aborting release to avoid publishing an unsigned manifest"
        )

    pub_proc = _run_releasesign(["pubkey", "--key-env", key_env], repo_root=repo_root)
    if pub_proc.returncode != 0:
        detail = (pub_proc.stderr or pub_proc.stdout).strip()
        raise RuntimeError(f"failed to derive public key from {key_env}: {detail}")

    derived = pub_proc.stdout.strip().lower()
    if derived != cfg.public_key_hex:
        raise RuntimeError(
            f"{key_env} derives public key {derived}, which does not match "
            f"publicKeyHex {cfg.public_key_hex} in {config_path}; aborting release"
        )

    sign_proc = _run_releasesign(
        ["sign", "--key-env", key_env, "--input", str(sums_path), "--output", str(sig_path)],
        repo_root=repo_root,
    )
    if sign_proc.returncode != 0:
        sig_path.unlink(missing_ok=True)
        detail = (sign_proc.stderr or sign_proc.stdout).strip()
        raise RuntimeError(f"failed to sign {sums_path}: {detail}")

    try:
        verify_assets(config_path, sums_path, sig_path, repo_root=repo_root)
    except Exception:
        sig_path.unlink(missing_ok=True)
        raise

    print(f"Signed and verified {sig_path} using pinned key {cfg.public_key_hex}")


def verify_assets(
    config_path: Path,
    sums_path: Path,
    sig_path: Path,
    repo_root: Path = REPO_ROOT,
) -> None:
    cfg = load_signing_config(config_path)
    if not sums_path.is_file() or sums_path.stat().st_size == 0:
        raise RuntimeError(f"checksum manifest {sums_path} is missing or empty")

    if not cfg.signing_enabled:
        if sig_path.exists():
            raise RuntimeError(
                f"unexpected signature file {sig_path} found while signingEnabled is false in {config_path}"
            )
        return

    if not sig_path.is_file() or sig_path.stat().st_size == 0:
        raise RuntimeError(
            f"required release signature {sig_path} is missing or empty while signingEnabled is true in {config_path}"
        )

    verify_proc = _run_releasesign(
        ["verify", "--pubkey", cfg.public_key_hex, "--input", str(sums_path), "--sig", str(sig_path)],
        repo_root=repo_root,
    )
    if verify_proc.returncode != 0:
        detail = (verify_proc.stderr or verify_proc.stdout).strip()
        raise RuntimeError(f"signature verification failed for {sig_path}: {detail}")


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    sub = parser.add_subparsers(dest="command", required=True)

    p_val = sub.add_parser("validate", help="validate release_signing.json")
    p_val.add_argument("--config", type=Path, default=DEFAULT_SIGNING_CONFIG)

    p_sign = sub.add_parser("sign-release", help="sign SHA256SUMS if enabled in config; abort on missing/mismatched key")
    p_sign.add_argument("--config", type=Path, default=DEFAULT_SIGNING_CONFIG)
    p_sign.add_argument("--sums", type=Path, required=True)
    p_sign.add_argument("--sig", type=Path, required=True)
    p_sign.add_argument("--key-env", default="SUNBOOK_RELEASE_SIGNING_KEY")
    p_sign.add_argument("--repo-root", type=Path, default=REPO_ROOT)

    p_ver = sub.add_parser("verify-assets", help="verify SHA256SUMS.sig presence and validity before publishing")
    p_ver.add_argument("--config", type=Path, default=DEFAULT_SIGNING_CONFIG)
    p_ver.add_argument("--sums", type=Path, required=True)
    p_ver.add_argument("--sig", type=Path, required=True)
    p_ver.add_argument("--repo-root", type=Path, default=REPO_ROOT)

    args = parser.parse_args(argv)
    try:
        if args.command == "validate":
            cfg = load_signing_config(args.config)
            if cfg.signing_enabled:
                print(
                    f"Release signing enabled: primary={cfg.public_key_hex} "
                    f"additional={len(cfg.additional_public_keys_hex)}"
                )
            else:
                print("Release signing disabled (unsigned GitHub Releases mode).")
        elif args.command == "sign-release":
            sign_release(
                config_path=args.config,
                sums_path=args.sums,
                sig_path=args.sig,
                key_env=args.key_env,
                repo_root=args.repo_root,
            )
        elif args.command == "verify-assets":
            verify_assets(
                config_path=args.config,
                sums_path=args.sums,
                sig_path=args.sig,
                repo_root=args.repo_root,
            )
            print("Verified release signing assets.")
    except (ValueError, RuntimeError) as exc:
        print(f"release_signing: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
