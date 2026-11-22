#!/usr/bin/env python3
"""Count words, lines and bytes of a file.

Arguments arrive as JSON on stdin; nothing is parsed by a shell.
"""

import json
import sys


def main() -> int:
    try:
        args = json.load(sys.stdin)
    except json.JSONDecodeError as exc:
        print(f"invalid arguments json: {exc}", file=sys.stderr)
        return 2

    path = args.get("path")
    if not isinstance(path, str) or not path:
        print("missing path argument", file=sys.stderr)
        return 2

    try:
        with open(path, "rb") as handle:
            data = handle.read()
    except OSError as exc:
        print(f"read file failed: {exc}", file=sys.stderr)
        return 1

    text = data.decode("utf-8", errors="replace")
    print(f"words={len(text.split())} lines={len(text.splitlines())} bytes={len(data)}")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
