#!/usr/bin/env python3
"""Reject release archives containing anything except one verified executable binary."""

import argparse
from pathlib import Path
import struct
import tarfile
import zipfile

PE_MACHINES = {
    "amd64": 0x8664,
    "arm64": 0xAA64,
}


def _infer_expected_arch(path: Path) -> str | None:
    name = path.name
    for arch in PE_MACHINES:
        if f"_{arch}." in name:
            return arch
    return None


def _verify_pe_binary(path: Path, data: bytes, expected_arch: str | None = None) -> None:
    if len(data) < 64 or data[:2] != b"MZ":
        raise ValueError(f"{path}: expected a Windows PE (MZ) binary")
    pe_offset = struct.unpack_from("<I", data, 0x3C)[0]
    if pe_offset + 24 > len(data) or data[pe_offset : pe_offset + 4] != b"PE\x00\x00":
        raise ValueError(f"{path}: invalid PE header signature")
    machine, num_sections = struct.unpack_from("<HH", data, pe_offset + 4)
    opt_hdr_size = struct.unpack_from("<H", data, pe_offset + 20)[0]
    if machine not in PE_MACHINES.values():
        raise ValueError(f"{path}: unsupported PE machine 0x{machine:04x}")
    arch = expected_arch or _infer_expected_arch(path)
    if arch is not None and machine != PE_MACHINES[arch]:
        raise ValueError(f"{path}: expected PE machine 0x{PE_MACHINES[arch]:04x} ({arch}), got 0x{machine:04x}")

    sec_table = pe_offset + 24 + opt_hdr_size
    rsrc_data = None
    for i in range(num_sections):
        off = sec_table + i * 40
        if off + 40 > len(data):
            break
        sec_name = data[off : off + 8].rstrip(b"\x00")
        if sec_name == b".rsrc":
            raw_size, raw_ptr = struct.unpack_from("<II", data, off + 16)
            if raw_ptr + raw_size <= len(data):
                rsrc_data = data[raw_ptr : raw_ptr + raw_size]
            break
    if not rsrc_data:
        raise ValueError(f"{path}: sunbook.exe is missing embedded .rsrc version metadata section")
    for marker in ("VS_VERSION_INFO", "SunBook", "sunbook.exe"):
        if marker.encode("utf-16le") + b"\x00\x00" not in rsrc_data:
            raise ValueError(f"{path}: embedded PE VersionInfo missing {marker!r}")


def _verify_zip(path: Path, expected_arch: str | None = None) -> None:
    with zipfile.ZipFile(path, "r") as bundle:
        infos = bundle.infolist()
        if len(infos) != 1 or infos[0].filename != "sunbook.exe":
            raise ValueError(f"{path}: expected only a root-level sunbook.exe binary")
        info = infos[0]
        unix_type = (info.external_attr >> 16) & 0o170000
        if info.is_dir() or (unix_type not in (0, 0o100000)) or info.file_size < 64:
            raise ValueError(f"{path}: sunbook.exe must be a regular executable file")
        data = bundle.read(info)
        _verify_pe_binary(path, data, expected_arch=expected_arch)


def _verify_targz(path: Path) -> None:
    with tarfile.open(path, "r:gz") as bundle:
        members = bundle.getmembers()
        if len(members) != 1 or members[0].name != "sunbook":
            raise ValueError(f"{path}: expected only a root-level sunbook binary")
        member = members[0]
        if not member.isfile() or member.mode != 0o755 or member.size < 4:
            raise ValueError(f"{path}: sunbook must be a regular executable (0755)")
        with bundle.extractfile(member) as binary:
            if binary.read(4) not in (b"\x7fELF", b"\xcf\xfa\xed\xfe"):
                raise ValueError(f"{path}: expected an ELF or Mach-O binary")


def verify_archive(path: Path, expected_arch: str | None = None) -> None:
    path = Path(path)
    if zipfile.is_zipfile(path):
        _verify_zip(path, expected_arch=expected_arch)
        return
    _verify_targz(path)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("archives", nargs="+", type=Path)
    for archive in parser.parse_args().archives:
        verify_archive(archive)
        print(f"Verified single-binary archive: {archive}")
