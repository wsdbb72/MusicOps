#!/usr/bin/env python3
"""MusicOps 版本号维护脚本。

版本规则（见 docs/开发与验证.md）：
- 版本号为三段式 X.Y.Z，保存在仓库根目录 VERSION。
- 默认递增修订号（Z+1）。
- 小版本号（修订号）逢 100 进位：Z 达到 100 时不再出现 1.0.100，
  而是进位为 Y+1、Z=0（例如 1.0.99 的下一个版本是 1.1.0）。
- 次版本号同样逢 100 进位到主版本号（Y+1 -> X+1, Y=0）。
- 显式 --minor / --major 用于发布 1.1.0 这类手动定标版本；发布时写入
  VERSION，并把要发布的版本号打印到标准输出，便于 CI 与发布脚本引用。
"""
from __future__ import annotations

import argparse
import pathlib
import re
import sys

_PATTERN = re.compile(r"^(\d+)\.(\d+)\.(\d+)$")
_CARRY_LIMIT = 100


def parse_version(version: str) -> tuple[int, int, int]:
    match = _PATTERN.fullmatch(version.strip())
    if not match:
        raise ValueError(f"invalid version: {version!r} (want X.Y.Z)")
    return int(match.group(1)), int(match.group(2)), int(match.group(3))


def format_version(major: int, minor: int, patch: int) -> str:
    return f"{major}.{minor}.{patch}"


def next_version(version: str) -> str:
    """Return the next patch version, carrying at 100 into minor/major."""
    major, minor, patch = parse_version(version)
    patch += 1
    if patch >= _CARRY_LIMIT:
        patch = 0
        minor += 1
        if minor >= _CARRY_LIMIT:
            minor = 0
            major += 1
    return format_version(major, minor, patch)


def bump_minor(version: str) -> str:
    major, minor, _ = parse_version(version)
    minor += 1
    if minor >= _CARRY_LIMIT:
        return format_version(major + 1, 0, 0)
    return format_version(major, minor, 0)


def bump_major(version: str) -> str:
    major, _, _ = parse_version(version)
    return format_version(major + 1, 0, 0)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Bump the MusicOps VERSION file")
    parser.add_argument("--file", default="VERSION", help="path to the VERSION file")
    parser.add_argument("--set", dest="explicit", metavar="X.Y.Z", help="set an explicit version")
    group = parser.add_mutually_exclusive_group()
    group.add_argument("--minor", action="store_true", help="bump minor (X.Y.0)")
    group.add_argument("--major", action="store_true", help="bump major (X+1.0.0)")
    parser.add_argument("--dry-run", action="store_true", help="print the result without writing")
    args = parser.parse_args(argv)

    path = pathlib.Path(args.file)
    current = path.read_text("ascii").strip()
    if args.explicit:
        major, minor, patch = parse_version(args.explicit)
        target = format_version(major, minor, patch)
    elif args.minor:
        target = bump_minor(current)
    elif args.major:
        target = bump_major(current)
    else:
        target = next_version(current)

    parse_version(target)  # 校验进位结果仍为合法 X.Y.Z
    if not args.dry_run:
        path.write_text(target + "\n", "ascii")
    print(target)
    return 0


if __name__ == "__main__":
    sys.exit(main())
