#!/usr/bin/env python3
"""Tests for persistent release signing config, workflow guards, and metadata stamping."""

from __future__ import annotations

import json
import os
from pathlib import Path
import subprocess
import sys
import tarfile
import tempfile
import unittest
import zipfile

SCRIPTS_DIR = Path(__file__).resolve().parent
REPO_ROOT = SCRIPTS_DIR.parent
if str(SCRIPTS_DIR) not in sys.path:
    sys.path.insert(0, str(SCRIPTS_DIR))

import release_signing  # noqa: E402


def _generate_keypair() -> tuple[str, str]:
    proc = subprocess.run(
        ["go", "run", "./cmd/releasesign", "keygen"],
        cwd=REPO_ROOT,
        capture_output=True,
        text=True,
        check=True,
    )
    pub = ""
    seed = ""
    for line in proc.stdout.splitlines():
        if line.startswith("PUBLIC_KEY_HEX="):
            pub = line.split("=", 1)[1].strip()
        elif line.startswith("PRIVATE_KEY_SEED_HEX="):
            seed = line.split("=", 1)[1].strip()
    assert len(pub) == 64 and len(seed) == 64, proc.stdout
    return pub, seed


class ReleaseSigningTests(unittest.TestCase):
    def test_tracked_repo_config_is_valid(self) -> None:
        cfg = release_signing.load_signing_config(release_signing.DEFAULT_SIGNING_CONFIG)
        self.assertIsInstance(cfg.signing_enabled, bool)

    def test_release_workflow_isolates_signing_secret_from_package_matrix(self) -> None:
        workflow = (REPO_ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        self.assertIn("  package:", workflow)
        self.assertIn("  publish:", workflow)
        package_block = workflow.split("  package:", 1)[1].split("  publish:", 1)[0]
        publish_block = workflow.split("  publish:", 1)[1]
        self.assertNotIn("SUNBOOK_RELEASE_SIGNING_KEY", package_block)
        self.assertNotIn("SUNBOOK_RELEASE_COSIGN_KEY", package_block)
        self.assertIn("scripts/release_signing.py validate", package_block)
        self.assertIn("SUNBOOK_RELEASE_SIGNING_KEY", publish_block)
        self.assertIn("SUNBOOK_RELEASE_COSIGN_KEY", publish_block)
        self.assertIn("scripts/release_signing.py sign-release", publish_block)
        self.assertIn("scripts/release_signing.py verify-assets", publish_block)

    def test_config_validation_rejects_inconsistent_states(self) -> None:
        k1 = "a" * 64
        k2 = "b" * 64
        invalid_cases = [
            {"signingEnabled": False, "publicKeyHex": k1, "additionalPublicKeysHex": []},
            {"signingEnabled": False, "publicKeyHex": "", "additionalPublicKeysHex": [k1]},
            {"signingEnabled": False, "publicKeyHex": "", "additionalPublicKeysHex": [], "coSignPublicKeyHex": k1},
            {"signingEnabled": True, "publicKeyHex": "", "additionalPublicKeysHex": []},
            {"signingEnabled": True, "publicKeyHex": "not-hex", "additionalPublicKeysHex": []},
            {"signingEnabled": True, "publicKeyHex": k1, "additionalPublicKeysHex": [k1]},
            {"signingEnabled": True, "publicKeyHex": k1, "additionalPublicKeysHex": [k2, k2]},
            {"signingEnabled": True, "publicKeyHex": k1, "additionalPublicKeysHex": [], "coSignPublicKeyHex": k1},
            {"signingEnabled": True, "publicKeyHex": k1, "additionalPublicKeysHex": [], "coSignPublicKeyHex": "bad"},
            {"signingEnabled": True, "publicKeyHex": k1, "extraKey": True},
        ]
        with tempfile.TemporaryDirectory(prefix="sunbook-sign-cfg-") as tmp:
            for idx, payload in enumerate(invalid_cases):
                cfg_path = Path(tmp) / f"bad-{idx}.json"
                cfg_path.write_text(json.dumps(payload), encoding="utf-8")
                with self.assertRaises(ValueError, msg=f"case {idx} should fail: {payload}"):
                    release_signing.load_signing_config(cfg_path)

            good_path = Path(tmp) / "good.json"
            good_path.write_text(
                json.dumps(
                    {
                        "signingEnabled": True,
                        "publicKeyHex": k1.upper(),
                        "additionalPublicKeysHex": [k2.upper()],
                        "coSignPublicKeyHex": k2.upper(),
                    }
                ),
                encoding="utf-8",
            )
            cfg = release_signing.load_signing_config(good_path)
            self.assertTrue(cfg.signing_enabled)
            self.assertEqual(cfg.public_key_hex, k1)
            self.assertEqual(cfg.additional_public_keys_hex, (k2,))
            self.assertEqual(cfg.co_sign_public_key_hex, k2)

    def test_sign_release_guards_missing_and_mismatched_keys(self) -> None:
        pub1, seed1 = _generate_keypair()
        pub2, seed2 = _generate_keypair()
        with tempfile.TemporaryDirectory(prefix="sunbook-sign-guard-") as tmp:
            tmp_path = Path(tmp)
            sums = tmp_path / "SHA256SUMS"
            sig = tmp_path / "SHA256SUMS.sig"
            sums.write_text(f"{'0' * 64}  sunbook_0.5.6_linux_amd64.tar.gz\n", encoding="utf-8")

            # 1. Disabled config skips signing and removes any stale signature.
            disabled_cfg = tmp_path / "disabled.json"
            disabled_cfg.write_text(
                json.dumps({"signingEnabled": False, "publicKeyHex": "", "additionalPublicKeysHex": []}),
                encoding="utf-8",
            )
            sig.write_text("stale", encoding="utf-8")
            proc = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(disabled_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env={k: v for k, v in os.environ.items() if k != "SUNBOOK_RELEASE_SIGNING_KEY"},
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc.returncode, 0, proc.stderr)
            self.assertFalse(sig.exists())

            # Stray signature while disabled fails verify-assets.
            sig.write_text("stray", encoding="utf-8")
            with self.assertRaises(RuntimeError):
                release_signing.verify_assets(disabled_cfg, sums, sig, repo_root=REPO_ROOT)
            sig.unlink()
            release_signing.verify_assets(disabled_cfg, sums, sig, repo_root=REPO_ROOT)

            # 2. Enabled config aborts when secret is missing.
            enabled_cfg = tmp_path / "enabled.json"
            enabled_cfg.write_text(
                json.dumps(
                    {
                        "signingEnabled": True,
                        "publicKeyHex": pub1,
                        "additionalPublicKeysHex": [pub2],
                    }
                ),
                encoding="utf-8",
            )
            env_missing = {k: v for k, v in os.environ.items() if k != "SUNBOOK_RELEASE_SIGNING_KEY"}
            proc_missing = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(enabled_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=env_missing,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(proc_missing.returncode, 0)
            self.assertIn("aborting release", proc_missing.stderr.lower())
            self.assertFalse(sig.exists())

            # 3. Enabled config aborts when secret does not match pinned publicKeyHex.
            env_mismatch = dict(env_missing, SUNBOOK_RELEASE_SIGNING_KEY=seed2)
            proc_mismatch = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(enabled_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=env_mismatch,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(proc_mismatch.returncode, 0)
            self.assertIn("does not match", proc_mismatch.stderr)
            self.assertFalse(sig.exists())

            # 4. Enabled config succeeds with matching secret and passes verify-assets.
            env_match = dict(env_missing, SUNBOOK_RELEASE_SIGNING_KEY=seed1)
            proc_ok = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(enabled_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=env_match,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc_ok.returncode, 0, proc_ok.stderr)
            self.assertTrue(sig.is_file())
            release_signing.verify_assets(enabled_cfg, sums, sig, repo_root=REPO_ROOT)

            # Tampering SHA256SUMS makes verify-assets fail.
            sums.write_text(f"{'1' * 64}  sunbook_0.5.6_linux_amd64.tar.gz\n", encoding="utf-8")
            with self.assertRaises(RuntimeError):
                release_signing.verify_assets(enabled_cfg, sums, sig, repo_root=REPO_ROOT)

    def test_dual_cosign_window_guards_and_independent_verification(self) -> None:
        pub_old, seed_old = _generate_keypair()
        pub_new, seed_new = _generate_keypair()
        _, seed_wrong = _generate_keypair()

        with tempfile.TemporaryDirectory(prefix="sunbook-cosign-") as tmp:
            tmp_path = Path(tmp)
            sums = tmp_path / "SHA256SUMS"
            sig = tmp_path / "SHA256SUMS.sig"
            sums.write_text(f"{'2' * 64}  sunbook_0.5.9_linux_amd64.tar.gz\n", encoding="utf-8")

            # Rotation window config: new key is primary, retiring old key co-signs.
            cosign_cfg = tmp_path / "cosign.json"
            cosign_cfg.write_text(
                json.dumps(
                    {
                        "signingEnabled": True,
                        "publicKeyHex": pub_new,
                        "additionalPublicKeysHex": [pub_old],
                        "coSignPublicKeyHex": pub_old,
                    }
                ),
                encoding="utf-8",
            )
            base_env = {
                k: v
                for k, v in os.environ.items()
                if k not in ("SUNBOOK_RELEASE_SIGNING_KEY", "SUNBOOK_RELEASE_COSIGN_KEY")
            }

            # Missing SUNBOOK_RELEASE_COSIGN_KEY aborts release.
            proc_missing = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(cosign_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=dict(base_env, SUNBOOK_RELEASE_SIGNING_KEY=seed_new),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(proc_missing.returncode, 0)
            self.assertIn("SUNBOOK_RELEASE_COSIGN_KEY", proc_missing.stderr)
            self.assertFalse(sig.exists())

            # Mismatched SUNBOOK_RELEASE_COSIGN_KEY aborts release.
            proc_wrong = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(cosign_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=dict(
                    base_env,
                    SUNBOOK_RELEASE_SIGNING_KEY=seed_new,
                    SUNBOOK_RELEASE_COSIGN_KEY=seed_wrong,
                ),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(proc_wrong.returncode, 0)
            self.assertIn("does not match", proc_wrong.stderr)
            self.assertFalse(sig.exists())

            # Matching primary + co-sign secrets create a 2-line signature verified by BOTH keys.
            proc_ok = subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "release_signing.py"),
                    "sign-release",
                    "--config",
                    str(cosign_cfg),
                    "--sums",
                    str(sums),
                    "--sig",
                    str(sig),
                ],
                cwd=REPO_ROOT,
                env=dict(
                    base_env,
                    SUNBOOK_RELEASE_SIGNING_KEY=seed_new,
                    SUNBOOK_RELEASE_COSIGN_KEY=seed_old,
                ),
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertEqual(proc_ok.returncode, 0, proc_ok.stderr)
            sig_lines = [ln for ln in sig.read_text(encoding="utf-8").splitlines() if ln.strip()]
            self.assertEqual(len(sig_lines), 2)
            release_signing.verify_assets(cosign_cfg, sums, sig, repo_root=REPO_ROOT)

            # Removing the co-sign line causes verify-assets to fail.
            sig.write_text(sig_lines[0] + "\n", encoding="utf-8")
            with self.assertRaises(RuntimeError):
                release_signing.verify_assets(cosign_cfg, sums, sig, repo_root=REPO_ROOT)

    def test_package_release_stamps_static_metadata_and_signing_keys(self) -> None:
        goos = subprocess.check_output(["go", "env", "GOOS"], cwd=REPO_ROOT, text=True).strip()
        goarch = subprocess.check_output(["go", "env", "GOARCH"], cwd=REPO_ROOT, text=True).strip()
        if goos not in ("darwin", "linux", "windows") or goarch not in ("amd64", "arm64"):
            self.skipTest(f"unsupported host platform {goos}/{goarch}")

        k1 = "1" * 64
        k2 = "2" * 64
        with tempfile.TemporaryDirectory(prefix="sunbook-pkg-test-") as tmp:
            tmp_path = Path(tmp)
            cfg_path = tmp_path / "release_signing.json"
            cfg_path.write_text(
                json.dumps(
                    {
                        "signingEnabled": True,
                        "publicKeyHex": k1,
                        "additionalPublicKeysHex": [k2],
                    }
                ),
                encoding="utf-8",
            )
            out_dir = tmp_path / "dist"
            env = {k: v for k, v in os.environ.items() if k != "SUNBOOK_RELEASE_SIGNING_KEY"}
            subprocess.run(
                [
                    sys.executable,
                    str(SCRIPTS_DIR / "package_release.py"),
                    "--version",
                    "v0.5.9",
                    "--os",
                    goos,
                    "--arch",
                    goarch,
                    "--signing-config",
                    str(cfg_path),
                    "--output",
                    str(out_dir),
                ],
                cwd=REPO_ROOT,
                env=env,
                check=True,
                capture_output=True,
                text=True,
            )
            if goos == "windows":
                archive = out_dir / f"sunbook_0.5.9_{goos}_{goarch}.zip"
                self.assertTrue(archive.is_file())
                with zipfile.ZipFile(archive, "r") as bundle:
                    bin_bytes = bundle.read("sunbook.exe")
            else:
                archive = out_dir / f"sunbook_0.5.9_{goos}_{goarch}.tar.gz"
                self.assertTrue(archive.is_file())
                with tarfile.open(archive, "r:gz") as bundle:
                    member = bundle.getmember("sunbook")
                    bin_bytes = bundle.extractfile(member).read()
            self.assertIn(b"SUNBOOK_BIN_META_V1:0.5.9:release:END_META", bin_bytes)
            self.assertIn(k1.encode("ascii"), bin_bytes)
            self.assertIn(k2.encode("ascii"), bin_bytes)


if __name__ == "__main__":
    unittest.main()
