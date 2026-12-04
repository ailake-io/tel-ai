#!/usr/bin/env sh
set -eu

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
  echo "usage: $0 <wheel-platform-tag> [output-directory]" >&2
  echo "example: $0 linux_x86_64 dist/python" >&2
  exit 2
fi

platform_tag=$1
case "$platform_tag" in
  *[!A-Za-z0-9_.]*|'')
    echo "invalid wheel platform tag: $platform_tag" >&2
    exit 2
    ;;
esac

repo_root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
sdk_root="$repo_root/sdks/python"
case "$platform_tag" in
  manylinux*_x86_64|musllinux*_x86_64|linux_x86_64) engine_name=tel-linux-amd64 ;;
  manylinux*_aarch64|musllinux*_aarch64|linux_aarch64) engine_name=tel-linux-arm64 ;;
  macosx*_x86_64) engine_name=tel-darwin-amd64 ;;
  macosx*_arm64) engine_name=tel-darwin-arm64 ;;
  win_amd64) engine_name=tel-windows-amd64.exe ;;
  win_arm64) engine_name=tel-windows-arm64.exe ;;
  *)
    echo "unsupported wheel platform tag: $platform_tag" >&2
    exit 2
    ;;
esac

engine="$sdk_root/src/tel/bin/$engine_name"
if [ ! -x "$engine" ]; then
  echo "Python SDK engine not found for this platform: $engine" >&2
  echo "build it first with scripts/build-engine-binary.sh <goos> <goarch>" >&2
  exit 1
fi

output_dir=${2:-"$repo_root/dist/python"}
mkdir -p "$output_dir"
output_dir=$(CDPATH= cd -- "$output_dir" && pwd)

python3 - "$sdk_root" "$engine_name" "$platform_tag" "$output_dir" <<'PY'
from base64 import urlsafe_b64encode
from csv import writer
from hashlib import sha256
from io import StringIO
from pathlib import Path
import re
import stat
import sys
import tomllib
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

sdk_root = Path(sys.argv[1])
engine_name, platform, output_dir = sys.argv[2:]
metadata = tomllib.loads((sdk_root / "pyproject.toml").read_text())
project = metadata["project"]
license_path = sdk_root / "LICENSE"
if not license_path.is_file():
    raise SystemExit(f"license file not found: {license_path}")
name = re.sub(r"[-_.]+", "_", project["name"])
version = project["version"]
filename = f"{name}-{version}-py3-none-{platform}.whl"
dist_info = f"{name}-{version}.dist-info"
wheel_path = Path(output_dir) / filename
package_root = sdk_root / "src" / "tel"

files: dict[str, bytes] = {}
permissions: dict[str, int] = {}
for source in sorted(package_root.rglob("*")):
    if not source.is_file() or "__pycache__" in source.parts or source.suffix == ".pyc":
        continue
    relative = source.relative_to(package_root)
    if relative.parts[0] == "bin" and source.name != engine_name:
        continue
    archive_path = (Path("tel") / relative).as_posix()
    files[archive_path] = source.read_bytes()
    permissions[archive_path] = stat.S_IMODE(source.stat().st_mode)

if f"tel/bin/{engine_name}" not in files:
    raise SystemExit(f"Engine binary was not included: {engine_name}")

requires = project.get("dependencies", [])
metadata_lines = [
    "Metadata-Version: 2.4",
    f"Name: {project['name']}",
    f"Version: {version}",
    f"License-Expression: {project['license']}",
    f"Requires-Python: {project['requires-python']}",
    *[f"Requires-Dist: {dependency}" for dependency in requires],
    "",
    "Typed agent SDK powered by the tel Go engine.",
    "",
]
files[f"{dist_info}/METADATA"] = "\n".join(metadata_lines).encode()
files[f"{dist_info}/licenses/LICENSE"] = license_path.read_bytes()
files[f"{dist_info}/WHEEL"] = (
    "Wheel-Version: 1.0\n"
    "Generator: tel-ai build-python-wheel.sh\n"
    "Root-Is-Purelib: false\n"
    f"Tag: py3-none-{platform}\n"
).encode()
files[f"{dist_info}/top_level.txt"] = b"tel\n"

record = StringIO(newline="")
csv = writer(record, lineterminator="\n")
for archive_path, content in sorted(files.items()):
    digest = urlsafe_b64encode(sha256(content).digest()).rstrip(b"=").decode()
    csv.writerow((archive_path, f"sha256={digest}", len(content)))
csv.writerow((f"{dist_info}/RECORD", "", ""))
files[f"{dist_info}/RECORD"] = record.getvalue().encode()

with ZipFile(wheel_path, "w", compression=ZIP_DEFLATED, compresslevel=6) as wheel:
    for archive_path, content in sorted(files.items()):
        entry = ZipInfo(archive_path)
        entry.compress_type = ZIP_DEFLATED
        entry.create_system = 3
        mode = permissions.get(archive_path, 0o644)
        entry.external_attr = (stat.S_IFREG | mode) << 16
        wheel.writestr(entry, content)

print(wheel_path)
PY
