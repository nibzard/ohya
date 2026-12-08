#!/usr/bin/env python3
"""Measure agent-facing text and its enforcement in one commit.

Usage: python3 audit/measure.py <commit> [--write <key>]

The script reads git objects only. It needs no checkout of the commit.
With --write, it stores the result under metrics.json[<key>].
Files under audit/ are not scanned. The directory holds the work of the audit
itself, and the baseline commit has no such directory.
"""
import json
import re
import subprocess
import sys
from datetime import datetime, timezone

INSTRUCTION_FILES = [
    "CLAUDE.md",
    "AGENTS.md",
    "MANIFESTO.md",
    "NOTES.md",
    "CONTRIBUTING.md",
    "BACKLOG.md",
    ".agents/skills/ohya-release/SKILL.md",
]
MCP_TEXT_FILES = [
    "internal/mcpserver/server.go",
    "internal/mcpserver/slim.go",
    "internal/mcpserver/annotate.go",
    "internal/mcpserver/guides.go",
]
LIMIT_PATTERNS = ["256 KiB", "500 rows", "500-row", "5 s deadline", "10 minutes"]
NOT_SCANNED = "audit/"
TEST_NAME = r"\bTest[A-Z][A-Za-z0-9_]*\b(?!\*)"


def git(repo, *args):
    return subprocess.run(
        ["git", "-C", repo, *args], capture_output=True, check=True
    ).stdout


def main():
    args = sys.argv[1:]
    if not args or args[0] in ("-h", "--help"):
        sys.exit(__doc__)
    commit = args[0]
    write_key = None
    if len(args) >= 3 and args[1] == "--write":
        write_key = args[2]
    repo = subprocess.run(
        ["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True, check=True
    ).stdout.strip()
    paths = git(repo, "ls-tree", "-r", "--name-only", "-z", commit).decode().split("\0")
    paths = [p for p in paths if p]
    cache = {}

    def blob(path):
        if path not in cache:
            cache[path] = git(repo, "show", f"{commit}:{path}")
        return cache[path]

    def exists(path):
        return path in paths

    out = {"commit": git(repo, "rev-parse", commit).decode().strip()}
    out["measured_utc"] = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    markdown = [p for p in paths if p.endswith(".md") and not p.startswith(NOT_SCANNED)]
    md_bytes = md_lines = 0
    groups = {}
    for p in markdown:
        data = blob(p)
        md_bytes += len(data)
        md_lines += data.count(b"\n")
        top = p.split("/")[0] if "/" in p else "(root)"
        g = groups.setdefault(top, {"files": 0, "bytes": 0, "lines": 0})
        g["files"] += 1
        g["bytes"] += len(data)
        g["lines"] += data.count(b"\n")
    out["markdown"] = {
        "files": len(markdown),
        "bytes": md_bytes,
        "lines": md_lines,
        "tokens_est": md_bytes // 4,
        "groups": groups,
    }

    files = {}
    for p in INSTRUCTION_FILES:
        if not exists(p):
            files[p] = None
            continue
        data = blob(p)
        lines = data.split(b"\n")
        head = lines[:2000]
        files[p] = {
            "bytes": len(data),
            "lines": data.count(b"\n"),
            "tokens_est": len(data) // 4,
            "first_2000_lines_bytes": len(b"\n".join(head)),
            "first_2000_lines_tokens_est": len(b"\n".join(head)) // 4,
        }
    out["instruction_files"] = files

    notes = files.get("NOTES.md")
    if notes:
        text = blob("NOTES.md").decode("utf-8", "replace")
        top = [l for l in text.split("\n") if l.startswith("- ")]
        dated = [l for l in top if re.search(r"20\d\d-\d\d-\d\d", l[:160])]
        out["notes"] = {
            "top_level_bullets": len(top),
            "top_level_bullets_with_date": len(dated),
            "sub_bullets": sum(1 for l in text.split("\n") if l.startswith("  - ")),
        }

    injected = sum(files[p]["bytes"] for p in ("CLAUDE.md", "AGENTS.md") if files.get(p))
    mandated = sum(files[p]["bytes"] for p in ("MANIFESTO.md", "NOTES.md") if files.get(p))
    first_read = (files["MANIFESTO.md"]["bytes"] if files.get("MANIFESTO.md") else 0) + (
        files["NOTES.md"]["first_2000_lines_bytes"] if notes else 0
    )
    out["context"] = {
        "always_injected_bytes": injected,
        "always_injected_tokens_est": injected // 4,
        "mandated_read_first_pass_bytes": first_read,
        "mandated_read_first_pass_tokens_est": first_read // 4,
        "mandated_read_full_bytes": mandated,
        "mandated_read_full_tokens_est": mandated // 4,
        "typical_session_start_tokens_est": (injected + first_read) // 4,
    }

    go_sources = [p for p in paths if p.endswith(".go")]
    test_names = set()
    for p in go_sources:
        test_names.update(re.findall(rb"\bfunc (Test[A-Z][A-Za-z0-9_]*)\(", blob(p)))
    test_names = {n.decode() for n in test_names}
    unknown = []
    link_total = link_broken = line_anchors = anchors_past_end = 0
    for p in markdown:
        text = blob(p).decode("utf-8", "replace")
        in_fence = False
        fence_lines = []
        fence_start = 0
        for n, line in enumerate(text.split("\n"), 1):
            if line.lstrip().startswith("```"):
                if in_fence:
                    for name in sorted(set(re.findall(TEST_NAME, "\n".join(fence_lines)))):
                        if name not in test_names:
                            unknown.append({"file": p, "line": fence_start, "name": name})
                    fence_lines = []
                else:
                    fence_start = n
                in_fence = not in_fence
                continue
            if in_fence:
                fence_lines.append(line)
                continue
            for code in re.findall(r"`([^`]+)`", line):
                for name in set(re.findall(TEST_NAME, code)):
                    if name not in test_names:
                        unknown.append({"file": p, "line": n, "name": name})
            for target in re.findall(r"\]\(([^)\s]+)\)", line):
                if re.match(r"^[a-z][a-z0-9+.-]*:", target) or target.startswith("#"):
                    continue
                link_total += 1
                if re.search(r"#L\d+", target):
                    line_anchors += 1
                rel = target.split("#")[0]
                base = p.rsplit("/", 1)[0] if "/" in p else ""
                resolved = rel if not base else f"{base}/{rel}"
                parts = []
                for seg in resolved.split("/"):
                    if seg == "..":
                        if parts:
                            parts.pop()
                    elif seg not in (".", ""):
                        parts.append(seg)
                resolved = "/".join(parts)
                if resolved not in paths and not any(
                    q.startswith(resolved.rstrip("/") + "/") for q in paths
                ):
                    link_broken += 1
                    unknown_link = {"file": p, "line": n, "target": target}
                    if "broken_links" not in out:
                        out["broken_links"] = []
                    out["broken_links"].append(unknown_link)
                elif resolved in paths:
                    span = re.search(r"#L(\d+)(?:-L(\d+))?$", target)
                    if span and int(span.group(2) or span.group(1)) > blob(resolved).count(b"\n"):
                        anchors_past_end += 1
    out["links"] = {
        "relative_links": link_total,
        "broken": link_broken,
        "line_anchors": line_anchors,
        "anchors_past_end": anchors_past_end,
    }
    per_file = {}
    for u in unknown:
        per_file[u["file"]] = per_file.get(u["file"], 0) + 1
    out["test_names_without_test"] = {
        "count": len(unknown),
        "per_file": per_file,
        "items": unknown,
    }

    limits = {}
    text_files = [p for p in paths if p.endswith((".md", ".go")) and not p.startswith(NOT_SCANNED)]
    for pat in LIMIT_PATTERNS:
        hits = 0
        for p in text_files:
            hits += blob(p).count(pat.encode())
        limits[pat] = hits
    out["limit_mentions"] = limits

    makefile = blob("Makefile").decode() if exists("Makefile") else ""
    recipe = []
    target = None
    for line in makefile.split("\n"):
        if re.match(r"^[a-z][a-z-]*:", line):
            target = line.split(":")[0]
            continue
        if target == "check" and line.startswith("\t"):
            recipe.append(line.strip())
    out["make_check"] = {
        "steps": recipe,
        "step_count": len(recipe),
        "checkers": sorted(
            {p.split("/")[1] for p in paths if p.startswith("cmd/")}
        ),
        "tracked_hook_files": [p for p in paths if p.startswith(".githooks/")],
    }

    mcp = {}
    for p in MCP_TEXT_FILES:
        if not exists(p):
            continue
        text = blob(p).decode("utf-8", "replace")
        sizes = [len(s.encode()) for s in re.findall(r"`([^`]*)`", text)]
        mcp[p] = {
            "backtick_strings": len(sizes),
            "largest_bytes": max(sizes) if sizes else 0,
            "total_bytes": sum(sizes),
        }
    out["mcp_text_templates"] = mcp
    out["method"] = {
        "tokens": "bytes / 4; no tokenizer",
        "mcp_text": "raw Go backtick string sizes; placeholders not expanded",
        "test_names": "names that match Test[A-Z]... in fenced blocks and inline code of tracked Markdown; "
                      "a name followed by * is a pattern and is not counted",
        "links": "relative Markdown link targets that do not resolve to a tracked path; "
                 "anchors_past_end counts line anchors whose last line is beyond the end of the target",
        "scope": "tracked Markdown and Go files outside " + NOT_SCANNED,
    }
    out["path_set"] = sorted(paths)
    print(json.dumps(out, indent=1, sort_keys=True))
    if write_key:
        target_path = "audit/metrics.json"
        with open(target_path) as f:
            metrics = json.load(f)
        payload = {k: v for k, v in out.items() if k != "path_set"}
        metrics.setdefault(write_key, {})
        metrics[write_key]["inventory"] = payload
        metrics["updated_utc"] = out["measured_utc"]
        with open(target_path, "w") as f:
            json.dump(metrics, f, indent=1, sort_keys=True)
            f.write("\n")


if __name__ == "__main__":
    main()
