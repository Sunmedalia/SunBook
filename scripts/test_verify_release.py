#!/usr/bin/env python3
"""Unit tests for scripts/verify_release.py covering Unix .tar.gz and Windows .zip PE archives."""

import io
from pathlib import Path
import struct
import sys
import tarfile
import tempfile
import unittest
import zipfile

sys.path.insert(0, str(Path(__file__).resolve().parent))
import verify_release


def _make_fake_pe(machine: int = 0x8664, include_rsrc: bool = True, markers=("VS_VERSION_INFO", "SunBook", "sunbook.exe")) -> bytes:
    pe_off = 0x80
    dos = bytearray(pe_off)
    dos[0:2] = b"MZ"
    struct.pack_into("<I", dos, 0x3C, pe_off)

    num_sections = 1 if include_rsrc else 0
    opt_size = 0xF0
    coff = struct.pack("<4sHHIIIHH", b"PE\x00\x00", machine, num_sections, 0, 0, 0, opt_size, 0x0022)
    opt = b"\x00" * opt_size

    if not include_rsrc:
        return bytes(dos) + coff + opt

    rsrc = b"".join(m.encode("utf-16le") + b"\x00\x00" for m in markers)
    raw_ptr = pe_off + len(coff) + opt_size + 40
    sec = struct.pack("<8sIIIIIIHHI", b".rsrc\x00\x00\x00", len(rsrc), 0x1000, len(rsrc), raw_ptr, 0, 0, 0, 0, 0x40000040)
    return bytes(dos) + coff + opt + sec + rsrc


class VerifyReleaseTests(unittest.TestCase):
    def test_valid_unix_targz(self):
        with tempfile.TemporaryDirectory() as tmp:
            arc = Path(tmp) / "sunbook_0.5.5_linux_amd64.tar.gz"
            with tarfile.open(arc, "w:gz") as tf:
                payload = b"\x7fELF" + b"\x00" * 64
                ti = tarfile.TarInfo("sunbook")
                ti.mode = 0o755
                ti.size = len(payload)
                tf.addfile(ti, io.BytesIO(payload))
            verify_release.verify_archive(arc)

    def test_valid_windows_zip(self):
        with tempfile.TemporaryDirectory() as tmp:
            arc = Path(tmp) / "sunbook_0.5.5_windows_amd64.zip"
            with zipfile.ZipFile(arc, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                info = zipfile.ZipInfo("sunbook.exe")
                info.external_attr = 0o100755 << 16
                zf.writestr(info, _make_fake_pe(machine=0x8664))
            verify_release.verify_archive(arc, expected_arch="amd64")

    def test_windows_zip_rejects_wrong_arch(self):
        with tempfile.TemporaryDirectory() as tmp:
            arc = Path(tmp) / "sunbook_0.5.5_windows_amd64.zip"
            with zipfile.ZipFile(arc, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                zf.writestr("sunbook.exe", _make_fake_pe(machine=0xAA64))
            with self.assertRaises(ValueError):
                verify_release.verify_archive(arc)

    def test_windows_zip_rejects_missing_version_info(self):
        with tempfile.TemporaryDirectory() as tmp:
            arc = Path(tmp) / "sunbook_0.5.5_windows_amd64.zip"
            with zipfile.ZipFile(arc, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                zf.writestr("sunbook.exe", _make_fake_pe(include_rsrc=False))
            with self.assertRaises(ValueError):
                verify_release.verify_archive(arc)

    def test_windows_zip_rejects_extra_files(self):
        with tempfile.TemporaryDirectory() as tmp:
            arc = Path(tmp) / "sunbook_0.5.5_windows_amd64.zip"
            with zipfile.ZipFile(arc, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                zf.writestr("sunbook.exe", _make_fake_pe())
                zf.writestr("README.md", "extra")
            with self.assertRaises(ValueError):
                verify_release.verify_archive(arc)


if __name__ == "__main__":
    unittest.main()
