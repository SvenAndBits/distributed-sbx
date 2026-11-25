"""Regenerate original, synthetic ISO fixtures (no third-party media).

Run from this directory with Python 3 and FFmpeg (libx264/libx265/libaom/aac).
These tools are needed only for regeneration, not Go tests or production.
Initial fixtures used FFmpeg 8.0.1. HEIC is muxed below from an encoded HEVC
still and the existing original EXIF TIFF fixture.
"""

from pathlib import Path
import struct
import subprocess
import tempfile


def ffmpeg(*args):
    subprocess.run(["ffmpeg", "-v", "error", "-y", *args], check=True)


ffmpeg("-f", "lavfi", "-i", "color=c=blue:s=64x48:r=25", "-f", "lavfi", "-i",
       "sine=frequency=440:sample_rate=48000", "-t", "0.4", "-c:v", "libx264",
       "-pix_fmt", "yuv420p", "-c:a", "aac", "-ac", "2", "-movflags", "+faststart", "av.mp4")
ffmpeg("-i", "av.mp4", "-c", "copy", "-movflags", "+faststart", "av.mov")
ffmpeg("-i", "av.mp4", "-vn", "-c:a", "copy", "tone.m4a")
ffmpeg("-f", "lavfi", "-i", "color=c=red:s=64x48", "-frames:v", "1", "-c:v", "libaom-av1",
       "-cpu-used", "8", "-still-picture", "1", "-pix_fmt", "yuv420p10le", "red10.avif")


def box(kind, data):
    return struct.pack(">I4s", len(data) + 8, kind.encode()) + data


def full(kind, data, version=0):
    return box(kind, bytes([version, 0, 0, 0]) + data)


with tempfile.TemporaryDirectory() as directory:
    still = str(Path(directory) / "still.mp4")
    ffmpeg("-f", "lavfi", "-i", "color=c=blue:s=64x48", "-frames:v", "1", "-c:v", "libx265",
           "-x265-params", "pools=1:frame-threads=1:log-level=error", "-pix_fmt", "yuv420p", still)
    encoded = Path(still).read_bytes()
    # This single-sample MP4 has exactly one mdat and one hvcC.
    def payload(kind):
        at = encoded.index(kind.encode())
        size = struct.unpack(">I", encoded[at-4:at])[0]
        return encoded[at+4:at-4+size]
    sample, hvcc = payload("mdat"), payload("hvcC")

exif = bytes(4) + Path("../exif.tiff").read_bytes()
ftyp = box("ftyp", b"heic" + bytes(4) + b"mif1heic")
ipco = box("ipco", full("ispe", struct.pack(">II", 64, 48)) +
           full("pixi", bytes([3, 8, 8, 8])) + box("hvcC", hvcc))
ipma = full("ipma", struct.pack(">IHB", 1, 1, 3) + bytes([0x81, 0x82, 0x83]))
iinf = full("iinf", struct.pack(">H", 2) +
            full("infe", struct.pack(">HH", 1, 0) + b"hvc1image\0", 2) +
            full("infe", struct.pack(">HH", 2, 0) + b"Exifexif\0", 2))


def meta(offset):
    iloc = full("iloc", bytes([0x44, 0]) + struct.pack(">H", 2) +
                struct.pack(">HHHII", 1, 0, 1, offset, len(sample)) +
                struct.pack(">HHHII", 2, 0, 1, offset + len(sample), len(exif)))
    return full("meta", full("hdlr", bytes(4) + b"pict" + bytes(12) + b"\0") +
                full("pitm", struct.pack(">H", 1)) + iloc + iinf +
                box("iprp", ipco + ipma) + full("iref", box("cdsc", struct.pack(">HHH", 2, 1, 1))))


Path("blue-exif.heic").write_bytes(ftyp + meta(len(ftyp) + len(meta(0)) + 8) + box("mdat", sample + exif))
