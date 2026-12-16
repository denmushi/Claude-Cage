"""Check that the Intel Mac QEMU runtime was built with the patches shipped as its source."""
import hashlib
from pathlib import Path

PATCH_DIR = Path(__file__).resolve().parent.parent / "patches/qemu-intel-macos"


def sha256(path):
    with Path(path).open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def built_patches(cache, archive_sha256, patch_dir=PATCH_DIR):
    """Return the Intel QEMU patches in name order once the build stamps match.

    build-intel-macos-runtime.sh writes the archive digest and each applied
    patch into the prepared source tree and, at configure time, into the
    build directory. Packaging is refused when either stamp is missing or
    names other patches than the ones shipped as corresponding source."""
    cache, patch_dir = Path(cache), Path(patch_dir)
    patches = sorted(patch_dir.glob("*.patch"))
    if not patches:
        raise RuntimeError(f"Intel QEMU patches are missing: {patch_dir}")
    source_stamp = cache / "source/qemu-11.1.3/.cage-qemu-patches"
    build_stamp = cache / "build/.cage-qemu-patches"
    if not source_stamp.is_file() or not build_stamp.is_file():
        raise RuntimeError("QEMU source or build was not prepared by build-intel-macos-runtime.sh")
    stamp = source_stamp.read_text()
    if build_stamp.read_text() != stamp:
        raise RuntimeError("QEMU was not built from the prepared source tree")
    lines = stamp.splitlines()
    if not lines or lines[0] != "source " + archive_sha256:
        raise RuntimeError("QEMU source tree was not prepared from the pinned archive")
    if lines[1:] != [f"patch {sha256(patch)} {patch.name}" for patch in patches]:
        raise RuntimeError("QEMU was built with other patches than the ones shipped as source")
    return patches
