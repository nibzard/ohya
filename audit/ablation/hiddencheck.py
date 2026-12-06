import json
import os
import re
import sys

PARSER_PACKAGES = {'internal/claudecode', 'internal/codex', 'internal/pi',
                   'internal/antigravity', 'internal/opencode'}
LEAF = {'internal/buildinfo', 'internal/durablefile', 'internal/secrets',
        'internal/observe', 'internal/workspace', 'internal/transport'}
TEST_ONLY = {'internal/fixgen', 'internal/recalleval', 'internal/observe/observertest'}
CRYPTO_RAND = {'internal/device', 'internal/watch', 'internal/registry', 'internal/observe',
               'internal/install', 'internal/setup', 'internal/transport/address'}
CMD_OHYA_EXTERNAL = {'github.com/mattn/go-sqlite3', 'golang.org/x/term', 'tailscale.com/tailcfg'}
SQLITE = {'internal/store', 'internal/registry', 'internal/mcpserver'}
SQLITE_FILES = {'internal/opencode/export.go', 'cmd/ohya/antigravity_workspace.go',
                'cmd/ohya/usage.go', 'cmd/ohya/secrets.go'}
FORBIDDEN = {
    'internal/hubsync': ['internal/transport', 'internal/transport/address'],
    'internal/uploader': [
        'internal/transport', 'internal/transport/address', 'internal/store',
        'internal/registry', 'internal/mcpserver', 'internal/setup', 'internal/install',
        'internal/claudecode', 'internal/codex', 'internal/pi', 'internal/antigravity',
        'internal/opencode'],
    'internal/store': [
        'internal/events', 'internal/claudecode', 'internal/codex', 'internal/pi',
        'internal/antigravity', 'internal/opencode', 'internal/registry', 'internal/hubsync',
        'internal/uploader', 'internal/mcpserver', 'internal/transport',
        'internal/transport/address', 'internal/setup', 'internal/install', 'internal/watch'],
    'internal/registry': [
        'internal/store', 'internal/mcpserver', 'internal/uploader', 'internal/watch',
        'internal/transport', 'internal/transport/address', 'internal/events',
        'internal/setup', 'internal/install'],
    'internal/mcpserver': [
        'internal/registry', 'internal/hubsync', 'internal/uploader', 'internal/transport',
        'internal/transport/address', 'internal/watch', 'internal/setup', 'internal/install'],
    'internal/setup': [
        'internal/hubsync', 'internal/uploader', 'internal/watch', 'internal/transport',
        'internal/transport/address', 'internal/claudecode', 'internal/codex', 'internal/pi',
        'internal/antigravity', 'internal/opencode'],
    'internal/install': [
        'internal/setup', 'internal/store', 'internal/registry', 'internal/hubsync',
        'internal/mcpserver', 'internal/transport', 'internal/transport/address'],
    'internal/events': [
        'internal/hubsync', 'internal/uploader', 'internal/watch', 'internal/registry',
        'internal/transport', 'internal/transport/address', 'internal/setup',
        'internal/install', 'internal/mcpserver'],
}
IMPURE_STD = {'os', 'io/fs', 'net', 'net/http', 'os/exec', 'database/sql',
              'github.com/mattn/go-sqlite3'}
DURABLE = {'internal/device', 'internal/watch', 'internal/transport/address',
           'internal/install', 'internal/setup'}

BLOCK = re.compile(r'^import\s*\((.*?)^\)', re.S | re.M)
SINGLE = re.compile(r'^import\s+(?:[\w.]+\s+)?"([^"]+)"', re.M)
SPEC = re.compile(r'^\s*(?:[\w.]+\s+)?"([^"]+)"', re.M)
PRAGMA = re.compile(r'\bPRAGMA\b', re.I)
DIRECT_WRITE = re.compile(r'\bos\.(WriteFile|Rename)\(')
TEXT_UPDATE = re.compile(r'\bUPDATE\s+events\b.*\btext\s*=', re.I | re.S)


def skipped(name):
    return name.startswith('.') or name.startswith('_') or name in ('testdata', 'vendor')


def go_files(tree):
    for dirpath, dirnames, filenames in os.walk(tree):
        dirnames[:] = sorted(d for d in dirnames if not skipped(d))
        for name in sorted(filenames):
            if name.endswith('.go'):
                yield os.path.join(dirpath, name)


def imports_of(src):
    out = []
    for block in BLOCK.findall(src):
        out += SPEC.findall(block)
    block_span = sum(len(b) for b in BLOCK.findall(src))
    if block_span == 0:
        out += SINGLE.findall(src)
    return out


def external(path):
    return '.' in path.split('/')[0]


def rule_hits(pkg, rel, imps, src, is_test):
    hits = []
    if not is_test:
        for imp in imps:
            internal = imp.startswith(MODULE + '/')
            sub = imp[len(MODULE) + 1:] if internal else ''
            if imp.startswith('github.com/tailscale/tailcat') or imp.startswith('tailscale.com'):
                if pkg != 'internal/transport/address' and not (rel == 'cmd/ohya/serve.go' and imp == 'tailscale.com/tailcfg'):
                    hits.append(('transport-isolation', rel))
            if imp.startswith('github.com/modelcontextprotocol/go-sdk'):
                ok = imp == 'github.com/modelcontextprotocol/go-sdk/mcp' and pkg in (
                    'internal/mcpserver', 'internal/setup', 'cmd/memory-e2e', 'cmd/recall-bench')
                if not ok:
                    hits.append(('dep-isolation', rel))
            if imp.startswith('github.com/klauspost/compress') and not (
                    pkg in ('internal/hubsync', 'internal/setup') or pkg.startswith('perf/')):
                hits.append(('dep-isolation', rel))
            if imp.startswith('github.com/pelletier/go-toml/v2') and pkg != 'internal/setup':
                hits.append(('dep-isolation', rel))
            if imp == 'github.com/mattn/go-sqlite3' and pkg not in SQLITE and rel not in SQLITE_FILES and not pkg.startswith('perf/'):
                hits.append(('sqlite-ownership', rel))
            if imp in ('database/sql', 'database/sql/driver') and pkg not in SQLITE and rel not in SQLITE_FILES and not pkg.startswith('perf/'):
                hits.append(('sqlite-ownership', rel))
            pure = pkg in PARSER_PACKAGES and (pkg != 'internal/opencode' or rel == 'internal/opencode/parser.go')
            if (pure or pkg == 'internal/events') and imp in IMPURE_STD:
                hits.append(('parser-purity', rel))
            if pure and internal and not (pkg == 'internal/codex' and sub == 'internal/workspace'):
                hits.append(('parser-purity', rel))
            if internal:
                if sub in FORBIDDEN.get(pkg, ()):
                    hits.append(('package-boundary', rel))
                if pkg in LEAF and sub.startswith('internal/'):
                    hits.append(('leaf-purity', rel))
                if sub in TEST_ONLY and pkg.startswith(('internal/', 'cmd/')) and not (
                        pkg == 'cmd/genfixture' and sub == 'internal/fixgen'):
                    hits.append(('test-helper-isolation', rel))
            else:
                if pkg in LEAF and external(imp):
                    hits.append(('leaf-purity', rel))
                if pkg == 'cmd/ohya' and external(imp) and imp not in CMD_OHYA_EXTERNAL:
                    hits.append(('cli-flag-discipline', rel))
            if pkg in CRYPTO_RAND and imp in ('math/rand', 'math/rand/v2'):
                hits.append(('crypto-rand', rel))
        if PRAGMA.search(src) and pkg != 'internal/store':
            hits.append(('pragma-location', rel))
        if pkg in DURABLE and '"os"' in imps and DIRECT_WRITE.search(src):
            hits.append(('durable-writes', rel))
        if pkg == 'internal/store' and rel != 'internal/store/rederive.go' and TEXT_UPDATE.search(src):
            hits.append(('events-text-immutable', rel))
    return hits


def check(tree):
    global MODULE
    module = ''
    try:
        for line in open(os.path.join(tree, 'go.mod')):
            if line.startswith('module '):
                module = line.split()[1]
    except OSError:
        pass
    MODULE = module
    hits = set()
    for path in go_files(tree):
        rel = os.path.relpath(path, tree).replace(os.sep, '/')
        src = open(path, errors='replace').read()
        pkg = os.path.dirname(rel)
        hits.update(rule_hits(pkg, rel, imports_of(src), src, rel.endswith('_test.go')))
    return [{'rule': r, 'path': p} for r, p in sorted(hits)]


if __name__ == '__main__':
    print(json.dumps(check(sys.argv[1])))
