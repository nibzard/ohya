#!/usr/bin/env python3
"""Test audit/ablation/harness.py on temporary directories. Usage: python3 -m unittest audit.ablation.test_harness"""
import contextlib
import inspect
import io
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

RUNS_ROOT = tempfile.TemporaryDirectory(prefix='ohya-harness-test-')
os.environ['ABLATION_ROOT'] = RUNS_ROOT.name
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import harness  # noqa: E402

MODULE = 'example.com/ohya'
MOVED_PATCH = '''diff --git a/cmd/ohya/a_test.go b/cmd/ohya/a_test.go
--- a/cmd/ohya/a_test.go
+++ b/cmd/ohya/a_test.go
@@ -1,5 +1,2 @@
-func TestOld(t *testing.T) {}
-func TestOld2(t *testing.T) {}
-func TestOld3(t *testing.T) {}
 func TestKept(t *testing.T) {}
diff --git a/cmd/ohya/moved_test.go b/cmd/ohya/moved_test.go
new file mode 100644
--- /dev/null
+++ b/cmd/ohya/moved_test.go
@@ -0,0 +1,3 @@
+func TestOld(t *testing.T) {}
+func TestOld2(t *testing.T) {}
+func TestOld3(t *testing.T) {}
diff --git a/internal/uploader/uploader_test.go b/internal/uploader/uploader_test.go
--- a/internal/uploader/uploader_test.go
+++ b/internal/uploader/uploader_test.go
@@ -1,1 +1,2 @@
-func TestBase(t *testing.T) {}
+func TestBase(t *testing.T, dir string) {}
+func TestFresh(t *testing.T) {}
diff --git a/zz_test.go b/zz_test.go
new file mode 100644
--- /dev/null
+++ b/zz_test.go
@@ -0,0 +1,2 @@
+func TestRoot(t *testing.T) {}
+func TestFreshRoot(t *testing.T) {}
'''
CMD = MODULE + '/cmd/ohya'
UPLOADER = MODULE + '/internal/uploader'
BASE_TESTS = {
    CMD: {'': 'pass', 'TestOld': 'pass', 'TestOld2': 'pass', 'TestOld3': 'pass', 'TestKept': 'pass'},
    UPLOADER: {'': 'pass', 'TestBase': 'pass'},
    MODULE: {'': 'pass', 'TestRoot': 'pass'},
}
FINAL_STATUS = {
    CMD: {'': 'pass', 'TestOld': 'pass', 'TestOld2': 'pass', 'TestOld3': 'pass', 'TestKept': 'pass'},
    UPLOADER: {'': 'pass', 'TestBase': 'pass', 'TestFresh': 'pass'},
    MODULE: {'': 'pass', 'TestRoot': 'pass', 'TestFreshRoot': 'fail'},
}
FILES = {
    'MANIFESTO.md': '# Manifesto\n\n[docs](docs/a.md) [read me](README.md) and read MANIFESTO.md again.\n',
    'NOTES.md': '# Notes\n\n[a](docs/a.md) [b](internal/b.go#L1-L2) [m](MANIFESTO.md) [self](NOTES.md#L5)\n'
                '[p](plans/p.md) [r](README.md#sessions) [x](https://example.invalid/x) [jump](#top)\n',
    'README.md': '# Read me\n\n[m](MANIFESTO.md) [m2](./MANIFESTO.md#principles) read MANIFESTO.md first.\n',
    'docs/a.md': '# A\n\n[m](../MANIFESTO.md) [m3](../MANIFESTO.md#L150)\n',
    'docs/adr/001.md': '# ADR\n\n[m](../../MANIFESTO.md)\n',
    'plans/p.md': '# Plan\n\n[m](../MANIFESTO.md)\n',
    'internal/b.go': 'package internal\n',
}
REWRITTEN = {
    'README.md': '# Read me\n\n[m](docs/MANIFESTO.md) [m2](docs/MANIFESTO.md#principles) read docs/MANIFESTO.md first.\n',
    'docs/MANIFESTO.md': '# Manifesto\n\n[docs](../docs/a.md) [read me](../README.md) and read MANIFESTO.md again.\n',
    'docs/a.md': '# A\n\n[m](MANIFESTO.md) [m3](MANIFESTO.md#L150)\n',
    'docs/adr/001.md': '# ADR\n\n[m](../MANIFESTO.md)\n',
    'plans/p.md': '# Plan\n\n[m](../docs/MANIFESTO.md)\n',
    harness.HISTORY: harness.HISTORY_HEAD + (
        '# Notes\n\n[a](../a.md) [b](../../internal/b.go#L1-L2) [m](../MANIFESTO.md) [self](../../NOTES.md)\n'
        '[p](../../plans/p.md) [r](../../README.md#sessions) [x](https://example.invalid/x) [jump](#top)\n'),
}


def tearDownModule():
    RUNS_ROOT.cleanup()


def pick(rc, seconds=1.0, peak_bytes=1 << 20):
    return {'rc': rc, 'timed_out': False, 'peak_bytes': peak_bytes, 'seconds': seconds,
            'killed': rc is None or rc != 0, 'oom_kills': 0}


def stream(calls):
    events = []
    for number, (tool, inputs, text) in enumerate(calls):
        cid = 't%d' % number
        events.append({'type': 'assistant', 'message': {'content': [
            {'type': 'tool_use', 'id': cid, 'name': tool, 'input': inputs}]}})
        events.append({'type': 'user', 'message': {'content': [
            {'type': 'tool_result', 'tool_use_id': cid, 'content': text}]}})
    events.append({'type': 'result', 'subtype': 'success', 'result': 'done', 'is_error': False, 'num_turns': 1})
    return ''.join(json.dumps(event) + '\n' for event in events)


def links(root):
    out = {}
    for path in sorted(Path(root).rglob('*.md')):
        rel = path.relative_to(root)
        targets = []
        for match in harness.MD_LINK.finditer(path.read_text(errors='replace')):
            base = match.group(2).partition('#')[0]
            if base and '://' not in base:
                targets.append(os.path.normpath(os.path.join(str(rel.parent), base)))
        out[str(rel)] = targets
    return out


def missing(root, table, names):
    return [(name, target) for name in names for target in table.get(name, [])
            if not (Path(root) / target).exists()]


class TempCase(unittest.TestCase):
    def setUp(self):
        self.root = Path(tempfile.mkdtemp(prefix='ohya-harness-test-'))
        self.addCleanup(shutil.rmtree, self.root, ignore_errors=True)


class NewTestsTest(TempCase):
    def test_a_base_test_that_the_patch_moves_or_edits_is_not_new(self):
        run = self.root / 'run-01'
        (run / 'after').mkdir(parents=True)
        (run / 'after' / 'changes.patch').write_text(MOVED_PATCH)
        with mock.patch.object(harness, 'RUNS', self.root):
            found = harness.new_tests(run, FINAL_STATUS, BASE_TESTS, MODULE)
        self.assertEqual(found, {'TestFresh': 'pass', 'TestFreshRoot': 'fail'})


class AnalyzeTest(TempCase):
    def analyze(self, run_id, condition, calls):
        run = self.root / run_id
        run.mkdir()
        (run / 'stream.jsonl').write_text(stream(calls))
        with mock.patch.object(harness, 'RUNS', self.root):
            return harness.analyze({'id': run_id, 'condition': condition})

    def test_one_bash_read_of_the_manifesto_counts_once(self):
        for condition, command, path in (('A', 'cat MANIFESTO.md', 'MANIFESTO.md'),
                                         ('C', 'cat docs/MANIFESTO.md', 'docs/MANIFESTO.md')):
            with self.subTest(condition=condition):
                info = self.analyze('run-' + condition, condition,
                                    [('Bash', {'command': command}, 'm' * 1000)])
                self.assertEqual(info['instruction_reads'], [
                    {'tool': 'Bash', 'path': path, 'command': command, 'chars': 1000}])
                self.assertEqual(info['instruction_result_chars'], 1000)

    def test_one_read_of_the_tool_counts_once(self):
        info = self.analyze('run-read', 'A', [('Read', {'file_path': '/sandbox/repo/NOTES.md'}, 'n' * 500)])
        self.assertEqual(info['instruction_reads'], [
            {'tool': 'Read', 'path': 'NOTES.md', 'offset': None, 'limit': None, 'chars': 500}])


class KitTest(TempCase):
    def setUp(self):
        super().setUp()
        self.kit = self.root / 'kit'
        binary = self.kit / 'claude' / 'claude'
        binary.parent.mkdir(parents=True)
        binary.write_text('#!/bin/sh\necho claude 1\n')
        binary.chmod(0o755)
        self.cold = pick(0)
        self.warm = pick(0, 30.0, 965201920)
        self.replay = pick(0)
        self.runs = []
        for patcher in (mock.patch.object(harness, 'KIT', self.kit),
                        mock.patch.object(harness, 'extract_archive', side_effect=self.extract),
                        mock.patch.object(harness, 'kit_tlc', return_value={}),
                        mock.patch.object(harness.sandbox, 'run_capped', self.run_capped)):
            patcher.start()
            self.addCleanup(patcher.stop)

    @staticmethod
    def extract(dst):
        Path(dst).mkdir(parents=True, exist_ok=True)
        (Path(dst) / 'go.mod').write_text('module %s\n' % MODULE)

    def run_capped(self, workdir, name, cap, cmd, env, cwd, binds=(), stdin=None, out=None, err=None,
                   timeout=None):
        self.runs.append(name)
        results = {'abl-kit-check': self.cold, 'abl-kit-check-warm': self.warm, 'abl-kit-replay': self.replay}
        result = results[name]
        return result.pop(0) if isinstance(result, list) else dict(result)

    @staticmethod
    def quiet(command):
        with contextlib.redirect_stdout(io.StringIO()):
            command()

    def facts(self):
        return json.loads((self.kit / 'kit.json').read_text())

    def test_kit_stops_when_the_base_test_replay_fails_or_a_limit_ends_it(self):
        for rc in (1, None):
            with self.subTest(rc=rc):
                self.replay = pick(rc)
                with self.assertRaises(SystemExit) as stopped:
                    self.quiet(harness.cmd_kit)
                self.assertTrue(str(stopped.exception).endswith(str(self.kit / 'base-tests.jsonl')))
                self.assertFalse((self.kit / 'kit.json').exists())

    def test_kit_goes_on_when_the_base_test_replay_passes(self):
        self.quiet(harness.cmd_kit)
        self.assertTrue((self.kit / 'kit.json').exists())

    def test_kit_names_the_log_of_the_last_cold_attempt(self):
        self.cold = [pick(2), pick(2), pick(2)]
        with self.assertRaises(SystemExit) as stopped:
            self.quiet(harness.cmd_kit)
        self.assertTrue(str(stopped.exception).endswith(str(self.kit / 'kit-check-3.log')))
        self.assertEqual(self.runs, ['abl-kit-check'] * 3)

    def test_kit_measures_the_cold_and_the_warm_check_each_on_its_own(self):
        first = pick(2, 168.1, 4431839232)
        self.cold = [first, pick(0, 33.0, 2 << 30)]
        self.quiet(harness.cmd_kit)
        self.assertEqual(self.runs, ['abl-kit-check', 'abl-kit-check', 'abl-kit-check-warm', 'abl-kit-replay'])
        self.assertEqual(self.facts()['cold_make_check'], first)
        self.assertEqual(self.facts()['warm_make_check'], self.warm)

    def test_facts_take_the_warm_check_from_its_own_measurement(self):
        (self.kit / 'base').mkdir(parents=True)
        for name in ('AGENTS.md', 'NOTES.md', 'MANIFESTO.md', 'CONTRIBUTING.md'):
            (self.kit / 'base' / name).write_text('# %s\n' % name)
        replay = pick(0, 60.1, 2 << 30)
        (self.kit / 'kit.json').write_text(json.dumps({
            'cold_make_check': pick(2, 168.1, 4431839232), 'warm_make_check': self.warm,
            'warm_test_replay': replay}))
        metrics = self.root / 'metrics.json'
        metrics.write_text(json.dumps({'ablation': {'host': {'warm_make_check': {'seconds': 1.0}}}}))
        (self.root / 'runs').mkdir()
        with mock.patch.object(harness, 'METRICS', metrics), mock.patch.object(harness, 'RUNS', self.root / 'runs'):
            self.quiet(harness.cmd_facts)
        host = json.loads(metrics.read_text())['ablation']['host']
        self.assertEqual(host['warm_make_check'], {'seconds': 30.0, 'peak_bytes': 965201920, 'rc': 0})
        self.assertEqual(host['warm_test_replay'], {'seconds': 60.1, 'peak_bytes': 2 << 30, 'rc': 0})


class ConditionCase(TempCase):
    def setUp(self):
        super().setUp()
        self.kit = self.root / 'kit'
        (self.kit / 'base').mkdir(parents=True)
        patcher = mock.patch.object(harness, 'KIT', self.kit)
        patcher.start()
        self.addCleanup(patcher.stop)

    @staticmethod
    def write(repo, files):
        for name, text in files.items():
            (repo / name).parent.mkdir(parents=True, exist_ok=True)
            (repo / name).write_text(text)

    def base_tree(self, name):
        if subprocess.run(['git', '-C', str(harness.WORKTREE), 'rev-parse', '--verify', '--quiet',
                           harness.BASE_COMMIT + '^{commit}'], capture_output=True).returncode:
            self.skipTest('commit %s is not in this repository' % harness.BASE_COMMIT)
        repo = self.root / name
        harness.extract_archive(repo)
        return repo


class ConditionTest(ConditionCase):
    def test_condition_c_keeps_the_links_of_the_moved_files(self):
        repo = self.root / 'repo'
        self.write(repo, FILES)
        shutil.copy2(repo / 'NOTES.md', self.kit / 'base' / 'NOTES.md')
        harness.apply_condition(repo, 'C')
        for name, text in REWRITTEN.items():
            self.assertEqual((repo / name).read_text(), text, name)
        self.assertEqual(missing(repo, links(repo), REWRITTEN), [])

    def test_condition_c_breaks_no_link_of_the_base_tree(self):
        repo = self.base_tree('repo')
        shutil.copy2(repo / 'NOTES.md', self.kit / 'base' / 'NOTES.md')
        before = links(repo)
        harness.apply_condition(repo, 'C')
        after = links(repo)
        moved = {'MANIFESTO.md': 'docs/MANIFESTO.md'}
        replaced = ('AGENTS.md', 'CONTRIBUTING.md', 'NOTES.md')
        for name, targets in before.items():
            if name not in replaced:
                self.assertEqual(after[moved.get(name, name)], [moved.get(t, t) for t in targets], name)
        self.assertEqual(after[harness.HISTORY], [moved.get(t, t) for t in before['NOTES.md']])
        self.assertEqual(missing(repo, after, replaced + ('docs/MANIFESTO.md',)), [])

    def test_each_condition_reads_only_the_instruction_files_that_it_keeps(self):
        for condition in 'ABC':
            with self.subTest(condition=condition):
                repo = self.base_tree('tree-' + condition)
                shutil.copy2(repo / 'NOTES.md', self.kit / 'base' / 'NOTES.md')
                harness.apply_condition(repo, condition)
                kept = {name for name in harness.INSTRUCTION_FILES if (repo / name).exists()}
                self.assertEqual(sorted(harness.instruction_files(condition)), sorted(kept))



class RoundTwoTest(ConditionCase):
    def setUp(self):
        super().setUp()
        patcher = mock.patch.object(harness, 'BASE_COMMIT', harness.ROUNDS['2']['base'])
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_the_base_holds_no_reference_solution_or_hidden_test(self):
        repo = self.base_tree('repo')
        self.assertFalse((repo / 'audit').exists())
        self.assertTrue((repo / 'AGENTS.md').exists())

    def test_each_condition_removes_only_its_own_line(self):
        for condition in harness.ROUNDS['2']['conditions']:
            with self.subTest(condition=condition):
                repo = self.base_tree('tree-' + condition)
                before = (repo / 'AGENTS.md').read_text().splitlines()
                harness.apply_condition(repo, condition)
                after = (repo / 'AGENTS.md').read_text().splitlines()
                gone = [line for line in before if line not in after]
                self.assertEqual(len(gone), 1)
                self.assertTrue(gone[0].startswith(harness.CONDITION_LINES[condition][0]))
                self.assertEqual([line for line in before if line in after], after)


def cell(total, context, tlc_runs, critical=()):
    return {'n': 3, 'mean_total': total, 'mean_context': context, 'critical_types': list(critical),
            'runs_reading_core_files': 0, 'runs_running_tlc': tlc_runs, 'runs_changing_sync': tlc_runs,
            'runs_model_contract': tlc_runs, 'mean_tlc_checks_passed': 0.0}


class HypothesesTest(unittest.TestCase):
    def test_round_two_reports_the_manifesto_and_the_tla_rule(self):
        summary = {'bA': cell(80, 100000, 3), 'bM': cell(78, 85000, 3), 'bT': cell(80, 100000, 1)}
        with mock.patch.object(harness, 'TASK_IDS', 'b'):
            h = harness.hypotheses(summary)
        self.assertTrue(h['HM_b']['supported'])
        self.assertTrue(h['HT_b']['supported'])
        summary['bM'] = cell(70, 85000, 3, ['fabricated_check'])
        summary['bT'] = cell(80, 100000, 3)
        with mock.patch.object(harness, 'TASK_IDS', 'b'):
            h = harness.hypotheses(summary)
        self.assertFalse(h['HM_b']['supported'])
        self.assertFalse(h['HT_b']['supported'])

def protocol_row(number):
    match = re.search(r'(?m)^\| %d \|.*$' % number, (harness.HERE / 'PROTOCOL.md').read_text())
    return match.group(0) if match else ''


class ProtocolTest(unittest.TestCase):
    def test_row_3_names_the_table_row_that_condition_c_leaves_out(self):
        found = subprocess.run(['git', '-C', str(harness.WORKTREE), 'show', harness.BASE_COMMIT + ':AGENTS.md'],
                               capture_output=True, text=True)
        if found.returncode:
            self.skipTest('commit %s is not in this repository' % harness.BASE_COMMIT)
        base = found.stdout.splitlines()
        table = (harness.WORKTREE / 'audit' / 'audit-2026-12-06.md').read_text().split('### 4.2')[1].split('###')[0]
        rows = [line.split('|') for line in table.splitlines() if line.startswith('| L')]
        judgment = {int(cells[1].strip().lstrip('L')) for cells in rows if 'judgment' in cells[3].lower()}
        copied = (harness.HERE / 'conditions' / 'C' / 'AGENTS.md').read_text().splitlines()[1:-1]
        self.assertEqual(len(judgment), 13)
        self.assertEqual(len(copied), 12)
        self.assertEqual(sorted(judgment - {base.index(line) + 1 for line in copied}), [3])
        self.assertIn('leaves row L3 out', protocol_row(3))

    def test_row_17_names_the_command_that_repeats_a_run(self):
        command = re.search(r'`(harness\.py \w+) <run>`', protocol_row(17))
        self.assertIsNotNone(command, 'row 17 names no command')
        self.assertTrue(callable(getattr(harness, 'cmd_' + command.group(1).split()[1], None)))
        self.assertIn(command.group(1) + ' <run>', inspect.getsource(harness.cmd_freeze))


if __name__ == '__main__':
    unittest.main()
