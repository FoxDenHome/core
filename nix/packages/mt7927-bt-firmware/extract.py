# Pull one firmware blob out of a MediaTek mtkwlan.dat container (read from the
# driver zip). Each entry is a NUL-terminated name, NUL padding, an optional
# 14-digit timestamp, then 4-byte aligned little-endian u32 offset and size.
# After extract_firmware.py in https://github.com/jetm/mediatek-mt7927-dkms
import struct
import sys
import zipfile

zip_path, name, out_path = sys.argv[1:]

with zipfile.ZipFile(zip_path) as zf:
    data = zf.read("mtkwlan.dat")

idx = data.find(name.encode())
if idx == -1:
    sys.exit(f"{name} not found in mtkwlan.dat")

pos = idx + len(name)
while pos < len(data) and data[pos] == 0:
    pos += 1
if data[pos : pos + 14].isdigit():
    pos += 14
pos = (pos + 3) & ~3

offset, size = struct.unpack_from("<II", data, pos)
blob = data[offset : offset + size]
if len(blob) != size:
    sys.exit(f"{name}: expected {size} bytes, got {len(blob)}")

with open(out_path, "wb") as f:
    f.write(blob)
print(f"{name}: {size} bytes")
