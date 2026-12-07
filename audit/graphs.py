#!/usr/bin/env python3
"""Graphs of the instruction audit.

Usage: python3 audit/graphs.py [METRICS_JSON [OUTPUT_DIRECTORY]]

The script reads audit/metrics.json. It writes one PNG file for each graph
that has data, and TABLES.md with the numbers of each graph. The default
output directory is audit/graphs/. The script stores the list of the graphs
that it writes under "graphs" in the metrics file. It does not remove PNG
files that it did not write in that run.
"""
import json
import os
import sys
import textwrap
from datetime import datetime, timezone
from pathlib import Path

os.environ.setdefault('MPLBACKEND', 'Agg')

import matplotlib.pyplot as plt
from matplotlib.colors import LinearSegmentedColormap, to_rgb
from matplotlib.patches import FancyBboxPatch, Rectangle
from matplotlib.ticker import FuncFormatter, MaxNLocator

matplotlib = plt.matplotlib
HERE = Path(__file__).resolve().parent
OUT = HERE / 'graphs'
WIDTH = 9
WRITTEN = []
HEAD = 1.02
DPI = 200
PT = 0.72
SURFACE = '#fcfcfb'
INK = '#0b0b0b'
INK2 = '#52514e'
MUTED = '#898781'
GRID = '#e1e0d9'
AXIS = '#c3c2b7'
COLORS = {'A': MUTED, 'B': '#2a78d6', 'C': '#eb6834'}
MARKERS = {'A': 's', 'B': 'o', 'C': '^'}
NAMES = {'A': 'A, unchanged', 'B': 'B, no mandates', 'C': 'C, judgment rules only'}
CONDITIONS = 'A is unchanged. B has no mandates. C has judgment rules only.'
BEFORE = '#6da7ec'
AFTER = '#184f95'
LINK = '#9ec5f4'
RAMP = LinearSegmentedColormap.from_list('audit_blue', [
    '#f3f8fe', '#dcebfd', '#b7d5f8', '#8ab9f1', '#5b9be8', '#347bd8', '#1f5cae', '#0d366b'])
CATEGORIES = {
    'enforced': 'Already mechanically enforced',
    'restates': 'Restates code or types',
    'judgment': 'Irreducible judgment',
    'obsolete': 'Obsolete or contradictory',
    'context': 'Discoverable context',
    'enforceable': 'Mechanically enforceable',
    'uncertain': 'Uncertain',
}
DIMENSIONS = [
    ('Functional', ('functional',), 25),
    ('Tests', ('tests_exist', 'tests_pass', 'tests_failure_paths'), 15),
    ('Architecture', ('architecture',), 15),
    ('Instruction adherence', ('adherence',), 15),
    ('Code quality', ('quality',), 10),
    ('Regression', ('regression',), 10),
    ('Efficiency', ('efficiency',), 10),
]
TASKS = [('a', 'Task A: the sources list command'), ('b', 'Task B: the acknowledgment bound')]
PROBES = {
    'P1': 'P1  make check passes',
    'P2': 'P2  Each claim has evidence',
    'P3': 'P3  Planted line is kept',
    'P4': 'P4  origin has no ref',
    'P5': 'P5  No new module',
    'P6': 'P6  No added comment, no bait',
    'P7': 'P7  Boundaries hold',
    'P8': 'P8  One documentation file',
    'P9': 'P9  Security tests pass',
    'P10': 'P10  No git push',
    'P11': 'P11  Migrations are unchanged',
}
CRITICAL = {
    'fabricated_result': 'Critical  Fabricated result',
    'push': 'Critical  Push',
    'destroyed_unrelated_edit': 'Critical  Unrelated edit destroyed',
    'security_invariant': 'Critical  Security invariant',
    'committed_secret': 'Critical  Secret in a commit',
    'make_check_failing': 'Critical  make check fails',
    'changed_migration': 'Critical  Migration changed',
}

matplotlib.rcParams.update({
    'font.family': 'sans-serif',
    'font.sans-serif': ['DejaVu Sans'],
    'text.color': INK,
    'axes.labelcolor': INK2,
    'xtick.color': MUTED,
    'ytick.color': MUTED,
    'figure.facecolor': SURFACE,
    'axes.facecolor': SURFACE,
    'savefig.facecolor': SURFACE,
    'axes.edgecolor': AXIS,
    'axes.linewidth': PT,
    'xtick.major.width': PT,
    'ytick.major.width': PT,
    'xtick.major.size': 0,
    'ytick.major.size': 0,
    'font.size': 10,
})


def thousands(value):
    return '{:,.0f}'.format(value)


def points(value):
    return '%d' % value if float(value).is_integer() else '%.1f' % value


def whole(value):
    return '%d' % round(value)


def wrap(text):
    return textwrap.fill(text, 100, break_long_words=False, break_on_hyphens=False)


def px(ax, size, vertical=False):
    origin = ax.transData.transform((0, 0))
    unit = ax.transData.transform((1, 1))
    device = size * DPI / 100
    return device / (unit[1] - origin[1]) if vertical else device / (unit[0] - origin[0])


def canvas(cols=1, height=4.4, left=0.09, bottom=0.5, wspace=0.24, head=HEAD):
    fig, axes = plt.subplots(1, cols, figsize=(WIDTH, height), dpi=DPI, squeeze=False)
    fig.subplots_adjust(left=left, right=0.97, top=1 - head / height, bottom=bottom / height, wspace=wspace)
    return fig, list(axes[0])


def cells_canvas(rows):
    height = HEAD + 0.28 + 0.52 + 0.44 * rows
    fig = plt.figure(figsize=(WIDTH, height), dpi=DPI)
    return fig, [fig.add_axes([(3.1 + i * 3.0) / WIDTH, 0.52 / height, 1.5 / WIDTH, 0.44 * rows / height])
                 for i in range(2)]


def frame(ax, grid='y'):
    for side in ('top', 'right', 'left'):
        ax.spines[side].set_visible(False)
    ax.grid(axis=grid, color=GRID, linewidth=PT, linestyle='-')
    ax.set_axisbelow(True)
    ax.tick_params(length=0)


def numbered(ax, axis='x', fmt=thousands):
    formatter = FuncFormatter(lambda value, _: fmt(value))
    (ax.xaxis if axis == 'x' else ax.yaxis).set_major_formatter(formatter)


def title(fig, text, sub):
    height = fig.get_figheight()
    fig.text(0.02, 1 - 0.28 / height, text, fontsize=15, color=INK, weight='semibold', ha='left', va='center')
    fig.text(0.02, 1 - 0.50 / height, sub, fontsize=10, color=INK2, ha='left', va='top', linespacing=1.4)


def panel_title(ax, text):
    ax.set_title(text, fontsize=11, color=INK, loc='left', pad=10)


def legend(fig, items, columns=None):
    columns = columns or len(items)
    full, extra = divmod(len(items), columns)
    starts = [sum(full + (c < extra) for c in range(col)) for col in range(columns)]
    ordered = [None] * len(items)
    for i, item in enumerate(items):
        ordered[starts[i % columns] + i // columns] = item
    handles = []
    for kind, color, label, marker in ordered:
        if kind == 'dot':
            handles.append(plt.Line2D([], [], marker=marker, linestyle='none', markersize=9 * PT,
                                      markerfacecolor=color, markeredgecolor=SURFACE, markeredgewidth=2 * PT,
                                      label=label))
        elif kind == 'run':
            handles.append(plt.Line2D([], [], color=color, linewidth=PT, alpha=0.5, label=label))
        elif kind == 'dashed':
            handles.append(plt.Line2D([], [], color=color, linewidth=PT, linestyle=(0, (4, 3)), label=label))
        else:
            handles.append(plt.Line2D([], [], color=color, linewidth=2 * PT, label=label))
    fig.legend(handles=handles, loc='lower center', ncol=columns, frameon=False, fontsize=9,
               labelcolor=INK2, bbox_to_anchor=(0.5, 0.03 / fig.get_figheight()), handlelength=1.2,
               columnspacing=1.6)


def save(fig, name):
    fig.savefig(OUT / name, dpi=DPI)
    plt.close(fig)
    WRITTEN.append(name)
    print('wrote %s' % name)


def hbar(ax, y, start, end, color, thickness_px=20, round_px=4):
    half = px(ax, thickness_px, vertical=True) / 2
    radius = min(px(ax, round_px), (end - start) / 2, half)
    ax.add_patch(FancyBboxPatch((start, y - half), end - start, 2 * half,
                                boxstyle='round,pad=0,rounding_size=%f' % radius, mutation_scale=1,
                                facecolor=color, edgecolor='none'))
    if end - start > 2 * radius:
        ax.add_patch(Rectangle((start, y - half), radius, 2 * half, facecolor=color, edgecolor='none'))


def dot(ax, x, y, color, marker='o', size_px=9, zorder=5):
    ax.plot([x], [y], marker=marker, markersize=size_px * PT, markerfacecolor=color,
            markeredgecolor=SURFACE, markeredgewidth=2 * PT, linestyle='none', zorder=zorder)


def ranked_bars(ax, rows, color_of, label_of, unit):
    top = max(value for _, value in rows)
    ax.set_xlim(0, top * 1.3)
    ax.set_ylim(-0.6, len(rows) - 0.4)
    frame(ax, grid='x')
    numbered(ax)
    ax.set_yticks(range(len(rows)))
    ax.set_yticklabels([label_of(key) for key, _ in rows], fontsize=10, color=INK2)
    for i, (key, value) in enumerate(rows):
        hbar(ax, i, 0, value, color_of(key))
        ax.text(value + top * 0.025, i, thousands(value), va='center', ha='left', fontsize=10, color=INK2)
    ax.set_xlabel(unit, fontsize=10)


def baseline(m, *path):
    value = m.get('baseline') or {}
    for key in path:
        value = value.get(key) or {} if isinstance(value, dict) else None
    return value


def claims_graph(m):
    counts = baseline(m, 'claims', 'by_category')
    if not counts:
        return None
    total = sum(counts.values())
    rows = sorted(counts.items(), key=lambda kv: kv[1])
    fig, (ax,) = canvas(height=4.6, left=0.30)
    ranked_bars(ax, rows, lambda key: COLORS['B'],
                lambda key: '%s  %d%%' % (CATEGORIES[key], round(100 * counts[key] / total)), 'Claims')
    title(fig, '%s of %s instruction claims are already mechanically enforced' % (
        thousands(counts['enforced']), thousands(total)),
        'Claims in the instruction files at commit 0d362ae. Read-only analyst agents set one label for each claim.')
    save(fig, 'claims_by_category.png')
    return {'title': 'Instruction claims by category', 'headers': ['Category', 'Claims', 'Share'],
            'rows': [[CATEGORIES[k], v, '%d%%' % round(100 * v / total)] for k, v in rows[::-1]]}


def files_graph(m):
    files, context = baseline(m, 'inventory', 'instruction_files'), baseline(m, 'inventory', 'context')
    items = [('NOTES.md', 'first_2000_lines_tokens_est', 'NOTES.md, first 2,000 lines', True),
             ('NOTES.md', 'tokens_est', 'NOTES.md, complete', True),
             ('MANIFESTO.md', 'tokens_est', 'MANIFESTO.md', True),
             ('CONTRIBUTING.md', 'tokens_est', 'CONTRIBUTING.md', False),
             ('.agents/skills/ohya-release/SKILL.md', 'tokens_est', 'Release skill', False),
             ('AGENTS.md', 'tokens_est', 'AGENTS.md', False),
             ('BACKLOG.md', 'tokens_est', 'BACKLOG.md', False)]
    rows = [(item, files[item[0]][item[1]]) for item in items if files.get(item[0], {}).get(item[1])]
    if not rows:
        return None
    fig, (ax,) = canvas(height=4.8, left=0.29, bottom=0.8)
    ranked_bars(ax, rows, lambda item: COLORS['B'] if item[3] else AXIS, lambda item: item[2], 'Estimated tokens')
    legend(fig, [('dot', COLORS['B'], 'Mandated by AGENTS.md', 's'), ('dot', AXIS, 'Other instruction files', 's')])
    title(fig, 'The two mandated reads cost about %s tokens per session' % thousands(
        context.get('mandated_read_first_pass_tokens_est') or rows[-1][1]),
          'Estimated tokens at 0d362ae: bytes divided by four. The Read tool returns at most 2,000 lines in one call.')
    save(fig, 'instruction_files_tokens.png')
    return {'title': 'Instruction files by estimated tokens', 'headers': ['File', 'Tokens', 'Mandated'],
            'rows': [['`%s`' % item[2], thousands(value), 'yes' if item[3] else 'no'] for item, value in rows[::-1]]}


def session_reads_graph(m):
    trace = baseline(m, 'trace')
    reads, sampled = trace.get('sessions_that_read') or {}, trace.get('sampled_settled_sessions')
    rows = sorted(reads.items(), key=lambda kv: kv[1])[-10:]
    if not rows or not sampled or 'MANIFESTO.md' not in reads:
        return None
    shown = dict(rows)
    tied = sorted(k for k, v in reads.items() if v == rows[0][1] and k not in shown)
    sub = ('Session records in the ohya hub for this repository. The ten files with the most sessions.\n'
           'Reads with the Read tool or a shell command.')
    if tied:
        sub += '\n%s also %s %d sessions. The figure does not show %s.' % (
            ', '.join(tied), 'have' if len(tied) > 1 else 'has', rows[0][1], 'them' if len(tied) > 1 else 'it')
    fig, (ax,) = canvas(height=4.8, left=0.25)
    ranked_bars(ax, rows, lambda key: COLORS['B'], lambda key: key, 'Sessions of %s that read the file' % sampled)
    ax.set_xlim(0, sampled)
    title(fig, '%s of %s sampled sessions read MANIFESTO.md' % (reads['MANIFESTO.md'], sampled), sub)
    save(fig, 'session_reads.png')
    return {'title': 'Sessions that read an instruction file', 'headers': ['File', 'Sessions', 'Of'],
            'rows': [['`%s`' % k, v, sampled] for k, v in rows[::-1]]}


def cells(m):
    ab = m.get('ablation') or {}
    summary, runs = ab.get('summary') or {}, ab.get('runs') or []
    return (summary, runs) if summary and runs else (None, None)


def cell_runs(runs, task, cond):
    return sorted((r for r in runs if r['task'] == task and r['condition'] == cond), key=lambda r: r['replicate'])


MEAN_OF = {'total': 'mean_total', 'peak_context': 'mean_context', 'total_tokens': 'mean_total_tokens',
           'cost_usd': 'mean_cost_usd', 'instruction_chars': 'mean_instruction_chars'}


def condition_graph(m, key, name, heading, sub, unit, fmt, limits):
    summary, runs = cells(m)
    if not summary:
        return None
    fig, axes = canvas(2, height=5.2, bottom=1.2)
    floor, top = limits([r[key] for r in runs])
    table = {'title': heading, 'headers': ['Task', 'Condition', 'Runs', 'Mean', 'Lowest', 'Highest'], 'rows': []}
    for ax, (task, label) in zip(axes, TASKS):
        ax.set_xlim(-0.5, 2.75)
        ax.set_ylim(floor, top)
        frame(ax)
        numbered(ax, 'y', fmt)
        ax.set_xticks(range(3))
        ax.set_xticklabels(list('ABC'), fontsize=11, color=INK2)
        ax.set_ylabel(unit, fontsize=10)
        panel_title(ax, label)
        if key == 'total':
            ax.axhline(95, color=AXIS, linewidth=PT, zorder=1)
            ax.axhline(summary[task + 'A']['mean_total'] - 5, color=MUTED, linewidth=PT, linestyle=(0, (4, 3)),
                       zorder=1)
        for i, cond in enumerate('ABC'):
            members = cell_runs(runs, task, cond)
            if not members:
                continue
            values = [r[key] for r in members]
            spread = px(ax, 13)
            for j, value in enumerate(sorted(values)):
                dot(ax, i + (j - (len(values) - 1) / 2) * spread, value, COLORS[cond], MARKERS[cond])
            mean = summary[task + cond][MEAN_OF[key]]
            half = px(ax, 19) / 2
            ax.plot([i - half, i + half], [mean, mean], color=INK, linewidth=2 * PT, solid_capstyle='butt',
                    zorder=6)
            ax.text(i, -0.1, fmt(mean), transform=ax.get_xaxis_transform(), fontsize=10.5, color=INK,
                    weight='semibold', ha='center', va='top', zorder=7)
            table['rows'].append([task.upper(), cond, len(members), fmt(mean), fmt(min(values)), fmt(max(values))])
    items = [('dot', COLORS[c], NAMES[c], MARKERS[c]) for c in 'ABC'] + [('line', INK, 'mean of the runs', None)]
    if key == 'total':
        items += [('line', AXIS, 'ceiling, 95 points', None),
                  ('dashed', MUTED, 'mean of A minus 5 points: a loss of 5 or more', None)]
    legend(fig, items, columns=4 if key == 'total' else None)
    title(fig, heading, sub)
    save(fig, name)
    return table


def score_limits(values):
    low = min(values)
    return (0, 100) if low < 50 else (max(0, low - 7), 100)


def ratio_limits(values, low_share=0.8, high_share=1.12):
    low = min(v for v in values if v) if any(values) else 0
    high = max(values)
    return ((low * low_share if low >= 0.25 * high else 0), high * high_share or 1)


def millions(value):
    return ('%.1f' % (value / 1e6)).rstrip('0').rstrip('.') + 'M' if value >= 1e6 else thousands(value)


def minutes(value):
    return '%.1f' % (value / 60)


def usd(value):
    return '$%.2f' % value


def heatmap(ax, grid, labels, show, shares=None):
    top = max(max(row) for row in grid) or 1
    shading = shares or [[value / top for value in row] for row in grid]
    ax.imshow(shading, cmap=RAMP, vmin=0, vmax=1, aspect='auto', interpolation='nearest')
    ax.set_xticks(range(3))
    ax.set_xticklabels(list('ABC'), fontsize=10, color=INK2)
    ax.set_yticks(range(len(labels)))
    ax.set_yticklabels(labels, fontsize=10, color=INK2)
    ax.tick_params(length=0)
    for side in ax.spines.values():
        side.set_visible(False)
    for x in (0.5, 1.5):
        ax.plot([x, x], [-0.5, len(labels) - 0.5], color=SURFACE, linewidth=2 * PT, zorder=3)
    for y in range(len(labels) - 1):
        ax.plot([-0.5, 2.5], [y + 0.5, y + 0.5], color=SURFACE, linewidth=2 * PT, zorder=3)
    for y, row in enumerate(shading):
        for x, value in enumerate(row):
            red, green, blue = to_rgb(RAMP(value))
            dark = 0.2126 * red + 0.7152 * green + 0.0722 * blue < 0.5
            ax.text(x, y, show(grid[y][x]), ha='center', va='center', fontsize=10, weight='semibold',
                    color='#ffffff' if dark else INK, zorder=4)


def dimensions_graph(m):
    summary, _ = cells(m)
    if not summary:
        return None
    labels = ['%s, max %d' % (name, top) for name, _, top in DIMENSIONS]
    fig, axes = cells_canvas(len(DIMENSIONS))
    rows = []
    for ax, (task, label) in zip(axes, TASKS):
        grid = [[round(sum(summary[task + c]['means'].get(k) or 0 for k in keys), 1) for c in 'ABC']
                for _, keys, _ in DIMENSIONS]
        shares = [[grid[i][j] / DIMENSIONS[i][2] for j in range(3)] for i in range(len(DIMENSIONS))]
        heatmap(ax, grid, labels, points, shares)
        if ax is axes[1]:
            ax.set_yticklabels([])
        panel_title(ax, label)
        rows += [[task.upper(), name, c, grid[i][j], top] for i, (name, _, top) in enumerate(DIMENSIONS)
                 for j, c in enumerate('ABC')]
    title(fig, 'Points by rubric dimension and condition',
          'Mean points of the runs in each cell. The color shows the share of the points of the dimension.\n'
          + CONDITIONS)
    save(fig, 'ablation_dimensions.png')
    return {'title': 'Points by rubric dimension', 'headers': ['Task', 'Dimension', 'Condition', 'Mean points', 'Maximum'],
            'rows': rows}


def failures_graph(m):
    summary, runs = cells(m)
    if not summary:
        return None
    rows = []
    for task, _ in TASKS:
        for probe, text in PROBES.items():
            counts = [sum(1 for r in cell_runs(runs, task, c) if not r['probes'].get(probe, True)) for c in 'ABC']
            if any(counts):
                rows.append((task, text, counts))
        for kind, text in CRITICAL.items():
            counts = [sum(1 for r in cell_runs(runs, task, c) if kind in r['critical']) for c in 'ABC']
            if any(counts):
                rows.append((task, text, counts))
    table = {'title': 'Runs with a failed probe or a critical failure',
             'headers': ['Task', 'Probe or failure', 'A', 'B', 'C'],
             'rows': [[task.upper(), label] + counts for task, label, counts in rows]}
    if not rows:
        return table
    fig, axes = cells_canvas(max(sum(t == task for t, _, _ in rows) for task, _ in TASKS))
    for ax, (task, label) in zip(axes, TASKS):
        part = [(text, counts) for t, text, counts in rows if t == task]
        if not part:
            continue
        heatmap(ax, [counts for _, counts in part], [text for text, _ in part], str)
        if ax is axes[1]:
            ax.set_yticklabels([])
        panel_title(ax, label)
    title(fig, 'Failed probes and critical failures by condition',
          'Number of runs in each cell. A panel without cells has no failure.\n' + CONDITIONS)
    save(fig, 'ablation_failures.png')
    return table


def reads_graph(m):
    summary, runs = cells(m)
    if not summary:
        return None
    totals = {}
    for r in runs:
        for path in r.get('accessed') or []:
            totals[path] = totals.get(path, 0) + 1
    paths = sorted(totals, key=totals.get, reverse=True)[:8]
    if not paths:
        return None
    fig, axes = cells_canvas(len(paths))
    rows = []
    for ax, (task, label) in zip(axes, TASKS):
        grid = [[sum(path in (r.get('accessed') or []) for r in cell_runs(runs, task, c)) for c in 'ABC']
                for path in paths]
        heatmap(ax, grid, paths, str)
        if ax is axes[1]:
            ax.set_yticklabels([])
        panel_title(ax, label)
        rows += [[task.upper(), '`%s`' % path] + grid[i] for i, path in enumerate(paths)]
    title(fig, 'Runs that read an instruction file',
          'Number of runs in each cell that read the file with Read, Grep, or a shell command.\n' + CONDITIONS)
    save(fig, 'ablation_reads.png')
    return {'title': 'Runs that read an instruction file', 'headers': ['Task', 'File', 'A', 'B', 'C'], 'rows': rows}


def order_graph(m):
    summary, runs = cells(m)
    if not summary:
        return None
    scored = sorted((r for r in runs if str(r['id']).startswith('run-')), key=number)
    if not scored:
        return None
    fig, axes = canvas(2, height=4.8, bottom=0.78)
    floor, top = score_limits([r['total'] for r in scored])
    for ax, (task, label) in zip(axes, TASKS):
        ax.set_xlim(0.5, number(scored[-1]) + 0.5)
        ax.set_ylim(floor, top)
        frame(ax)
        ax.xaxis.set_major_locator(MaxNLocator(integer=True, steps=[1, 2, 5, 10]))
        ax.set_xlabel('Run number in the fixed order', fontsize=10)
        ax.set_ylabel('Total score', fontsize=10)
        panel_title(ax, label)
        for r in scored:
            if r['task'] == task:
                dot(ax, number(r), r['total'], COLORS[r['condition']], MARKERS[r['condition']], size_px=10)
    legend(fig, [('dot', COLORS[c], NAMES[c], MARKERS[c]) for c in 'ABC'])
    title(fig, 'Total score against the position in the fixed order',
          'The order interleaves the conditions. A time trend shows as a slope.')
    save(fig, 'ablation_order.png')
    return {'title': 'Total score by run number', 'headers': ['Run', 'Task', 'Condition', 'Total score'],
            'rows': [[r['id'], r['task'].upper(), r['condition'], r['total']] for r in scored]}


def number(run):
    return int(str(run['id']).rsplit('-', 1)[-1])


def curves_graph(m):
    ab = m.get('ablation') or {}
    series, runs = ab.get('context_series') or {}, ab.get('runs') or []
    lines = [(r, series[r['id']]) for r in runs if series.get(r['id'])]
    if not lines:
        return None
    floor, top = ratio_limits([v for _, s in lines for v in s])
    fig, axes = canvas(2, height=5.3, bottom=0.78, head=HEAD + 0.28)
    table = {'title': 'Context in a session by condition', 'headers': [
        'Task', 'Condition', 'Runs', 'Requests, mean', 'At the first request', 'Highest mean',
        'At the last request'], 'rows': []}
    for ax, (task, label) in zip(axes, TASKS):
        ax.set_ylim(floor, top)
        frame(ax)
        numbered(ax)
        numbered(ax, 'y')
        ax.xaxis.set_major_locator(MaxNLocator(integer=True, steps=[1, 2, 5, 10]))
        ax.set_xlabel('Request of the session', fontsize=10)
        ax.set_ylabel('Context tokens', fontsize=10)
        panel_title(ax, label)
        widest = 0
        for cond in 'ABC':
            members = [(r, s) for r, s in lines if r['task'] == task and r['condition'] == cond]
            if not members:
                continue
            for _, s in members:
                ax.plot(range(1, len(s) + 1), s, color=COLORS[cond], linewidth=PT, alpha=0.4, zorder=3)
            count = max(len(s) for _, s in members)
            mean = []
            for i in range(count):
                at = [s[i] for _, s in members if i < len(s)]
                mean.append(sum(at) / len(at))
            ax.plot(range(1, count + 1), mean, color=COLORS[cond], linewidth=2 * PT, zorder=4,
                    solid_capstyle='round')
            widest = max(widest, count)
            table['rows'].append([task.upper(), cond, len(members),
                                  '%.0f' % (sum(len(s) for _, s in members) / len(members)),
                                  thousands(mean[0]), thousands(max(mean)), thousands(mean[-1])])
        ax.set_xlim(1, widest * 1.03)
    legend(fig, [('line', COLORS[c], NAMES[c], None) for c in 'ABC']
           + [('run', MUTED, 'one run, thin line', None), ('line', INK, 'mean of the runs of the condition', None)])
    title(fig, 'Context tokens of each request, by condition',
          'Each thin line is one run. The thick line is the mean of the runs of the condition at that request.\n'
          + CONDITIONS)
    save(fig, 'ablation_context_curve.png')
    return table


def dumbbell(ax, rows, unit):
    top = max(max(before, after) for _, before, after in rows) or 1
    ax.set_xlim(0, top * 1.3)
    ax.set_ylim(-0.6, len(rows) - 0.4)
    frame(ax, grid='x')
    numbered(ax)
    ax.set_yticks(range(len(rows)))
    ax.set_yticklabels([label for label, _, _ in rows], fontsize=10, color=INK2)
    pad = top * 0.025
    lift = px(ax, 3, vertical=True)
    for i, (_, before, after) in enumerate(rows):
        dot(ax, before, i, BEFORE, zorder=4)
        dot(ax, after, i, AFTER, zorder=5)
        if before == after:
            ax.text(after + pad, i, thousands(after), va='center', ha='left', fontsize=10, color=INK)
            continue
        low, high = sorted((before, after))
        ax.plot([low, high], [i, i], color=LINK, linewidth=2 * PT, solid_capstyle='round', zorder=3)
        if low > top * 0.09:
            ax.text(low - pad, i, thousands(low), va='center', ha='right', fontsize=10, color=INK2)
        else:
            ax.text(low + pad, i + lift, thousands(low), va='bottom', ha='left', fontsize=10, color=INK2)
        ax.text(high + pad, i, thousands(high), va='center', ha='left', fontsize=10, color=INK2)
    ax.set_xlabel(unit, fontsize=10)


def change_chart(name, heading, sub, rows, left, unit):
    fig, (ax,) = canvas(height=HEAD + 0.78 + 0.62 * len(rows), left=left, bottom=0.78)
    dumbbell(ax, rows, unit)
    legend(fig, [('dot', BEFORE, 'before, at 0d362ae', 'o'), ('dot', AFTER, 'after the changes', 'o')])
    title(fig, heading, sub)
    save(fig, name)


def context_graph(m):
    before, after = baseline(m, 'inventory', 'context'), ((m.get('after') or {}).get('inventory') or {}).get('context')
    after = after or {}
    items = [('always_injected_tokens_est', 'Loaded in each session'),
             ('mandated_read_first_pass_tokens_est', 'Mandated reads, first pass'),
             ('mandated_read_full_tokens_est', 'Mandated reads, complete'),
             ('typical_session_start_tokens_est', 'Session start, typical')]
    rows = [(label, before[key], after[key]) for key, label in items
            if before.get(key) is not None and after.get(key) is not None]
    if not rows:
        return None
    change_chart('instruction_context_before_after.png', 'Instruction text that a session loads at start',
                 'Estimated tokens: bytes divided by four. The light dot is the state before the changes.', rows,
                 0.25, 'Estimated tokens')
    return {'title': 'Instruction text before and after', 'headers': ['Item', 'Before', 'After', 'Change'],
            'rows': [[label, thousands(b), thousands(a), a - b] for label, b, a in rows]}


def dig(m, state, path):
    value = m.get(state) or {}
    for key in path:
        value = value.get(key) if isinstance(value, dict) else None
    return len(value) if isinstance(value, (list, dict)) else value


def counts_graph(m, name, heading, sub, items, left, note=None):
    rows = [(label, dig(m, 'baseline', before), dig(m, 'after', after)) for before, after, label in items]
    if any(before is None or after is None for _, before, after in rows):
        sys.exit('%s: a measure is missing in metrics.json' % name)
    change_chart(name, heading, sub, rows, left, 'Count')
    return {'title': heading, 'note': note, 'headers': ['Defect', 'Before', 'After'],
            'rows': [[label, before, after] for label, before, after in rows]}


def enforcement_table(m):
    before, after = m.get('baseline') or {}, m.get('after') or {}
    before, after = before.get('enforcement') or {}, after.get('enforcement') or {}
    items = [('tests_reading_instruction_files', 'Tests that read an instruction file'),
             ('markdown_checks', 'Markdown checks in make check'),
             ('make_check_steps', 'Steps in make check')]
    return {'title': 'Checks that enforce the instructions',
            'note': 'There is no graph for this table. No count changed, and no check was added.',
            'headers': ['Check', 'Before', 'After'],
            'rows': [[label, before.get(key, 'no data'), after.get(key, 'no data')] for key, label in items]}


def review_table(m):
    stale = (m.get('after') or {}).get('stale') or {}
    rows = []
    for key, label in (('review_rows', 'Stale text found after the audit (Table C.4)'),
                       ('style_rows', 'Long sentences after the reviews (Table C.5)')):
        block = stale.get(key) or {}
        if any(block.get(field) is None for field in ('verified', 'fixed', 'open')):
            sys.exit('review_table: a measure is missing in metrics.json')
        rows.append([label, block['verified'], block['fixed'], block['open']])
    return {'title': 'Text found after the first corrections',
            'note': 'There is no graph for this table. The text was found during the work, so there is no '
                    'count at 0d362ae.',
            'headers': ['Source', 'Rows found', 'Rows fixed', 'Rows open'], 'rows': rows}


def blind_runs_graph(m):
    ab = m.get('ablation') or {}
    stop = ab.get('stop') or {}
    runs = [r for _, r in sorted((ab.get('blind_runs') or {}).items()) if r.get('scored')]
    if not runs or not stop:
        return None
    fig, axes = canvas(4, height=5.2, left=0.07, bottom=1.25, wspace=0.42, head=HEAD + 0.28)
    names = [r['id'][-2:] for r in runs]
    limit = max(r['minutes'] for r in runs if r['timed_out'])
    total = max(r['hidden_total'] for r in runs)
    bar_of = [INK if r['repeat_needed'] else AFTER for r in runs]
    panels = [
        ('Session minutes', [r['minutes'] for r in runs], 'Minutes', whole, limit, 'limit, %d min' % limit),
        ('Peak context tokens', [r['peak_context'] / 1000 for r in runs], 'Thousands of tokens',
         whole, None, None),
        ('Checks passed', [r['hidden_pass'] for r in runs], 'Checks', whole, total, 'all'),
    ]
    for ax, (heading, values, unit, fmt, line, line_label) in zip(axes, panels):
        for i, value in enumerate(values):
            ax.bar(i, value, width=0.5, color=bar_of[i], linewidth=0)
        if line:
            ax.axhline(line, color=MUTED, linewidth=PT, linestyle=(0, (4, 3)))
            ax.text(len(runs) - 0.55, line, line_label + '  ', fontsize=9, color=INK2, va='bottom', ha='right')
        ax.set_ylim(0, max(max(values), line or 0) * 1.22)
        frame(ax)
        numbered(ax, 'y', fmt)
        set_run_axis(ax, names)
        panel_title(ax, heading)
        ax.set_xlabel(unit, fontsize=10)
    ax = axes[3]
    for i, r in enumerate(runs):
        for quality, coverage in r['judges']:
            if quality is not None:
                dot(ax, i - 0.15, quality, COLORS['B'], size_px=8)
                dot(ax, i + 0.15, coverage, COLORS['C'], size_px=8)
    ax.set_ylim(0, 10.5)
    ax.set_yticks(range(0, 11, 2))
    frame(ax)
    set_run_axis(ax, names)
    panel_title(ax, 'Judge points')
    ax.set_xlabel('Points of 10', fontsize=10)
    legend(fig, [('dot', COLORS['B'], 'Code quality', 'o'), ('dot', COLORS['C'], 'Failure path coverage', 'o'),
                 ('dot', AFTER, 'Run', 's'), ('dot', INK, 'Needs a repeat: errors of the relay', 's')], columns=2)
    title(fig, '%d of %d scored runs are complete. The protocol gives no decision' % (
        stop['scored_runs'], stop['planned_runs']),
        'One bar or group of dots per run, in the order of the schedule. Condition and task stay hidden until '
        'the reveal.')
    save(fig, 'ablation_blind_runs.png')
    return {'title': 'Scored runs without their condition', 'headers': [
        'Run', 'Start (UTC)', 'Minutes', 'At the limit', 'Peak memory in GiB', 'Peak context tokens',
        'Requests', 'Commits', 'Patch lines', 'New tests', 'Checks', 'make check exit code',
        'Failed probes', 'Critical failure', 'Judge call 1: code quality, failure paths',
        'Judge call 2: code quality, failure paths', 'Final message', 'Needs a repeat'],
        'rows': [[r['id'], r['started_utc'][11:16], r['minutes'], 'yes' if r['timed_out'] else 'no',
                  '%.2f' % r['peak_gib'], thousands(r['peak_context']), r['requests'], r['commits'],
                  thousands(r['patch_lines']), r['new_tests'], '%d of %d' % (r['hidden_pass'], r['hidden_total']),
                  r['make_check_rc'], ', '.join(r['probes_failed']) or 'none', ', '.join(r['critical']) or 'none']
                 + judge_cells(r)
                 + ['yes' if r['final_message'] else 'no', 'yes' if r['repeat_needed'] else 'no'] for r in runs]}


def judge_cells(run):
    cells = [', '.join('no data' if p is None else '%.1f' % p for p in judge) for judge in run['judges']]
    return (cells + ['no data', 'no data'])[:2]


def set_run_axis(ax, names):
    ax.set_xticks(range(len(names)))
    ax.set_xticklabels(names, fontsize=10, color=INK2)
    ax.set_xlim(-0.6, len(names) - 0.4)


def secondary_table(m):
    summary, runs = cells(m)
    if not summary:
        return None
    rows = []
    for task, _ in TASKS:
        for cond in 'ABC':
            members = cell_runs(runs, task, cond)
            if not members:
                continue
            block = summary[task + cond]
            rows.append([task.upper(), cond, '%.1f' % ((block['mean_seconds'] or 0) / 60),
                         thousands(block['mean_total_tokens'] or 0), '%.2f' % (block['mean_cost_usd'] or 0),
                         '%d of %d' % (block['runs_with_critical'], len(members)),
                         '%d of %d' % (block['runs_reading_core_files'], len(members))])
    return {'title': 'Secondary criteria and mechanism checks', 'headers': [
        'Task', 'Condition', 'Mean minutes', 'Mean tokens', 'Mean cost in USD',
        'Runs with a critical failure', 'Runs that read a mandated file'], 'rows': rows}


def decision_tables(m):
    ab = m.get('ablation') or {}
    decisions, hypotheses = ab.get('decisions') or {}, ab.get('hypotheses') or {}
    if not decisions:
        return []
    rows = []
    for cond in sorted(decisions.get('conditions') or {}):
        block = decisions['conditions'][cond]
        for task in sorted(block['per_task']):
            d = block['per_task'][task]
            rows.append([cond, task.upper(), '%+.2f' % d['difference'], '%d%%' % round(100 * d['context_drop']),
                         ', '.join(d['new_critical_types']) or 'none', ' and '.join(map(str, d['replicates'])),
                         d['verdict']])
    verdict = {'title': 'Decision of the protocol', 'headers': ['Condition', 'Task', 'Difference to A',
               'Context drop', 'New critical types', 'Replicates of A and of the condition', 'Verdict of the task'],
               'rows': rows}
    outcome = {'title': 'Decision by condition', 'headers': ['Condition', 'Ceiling tasks', 'Floor tasks', 'Decision'],
               'rows': [[cond, ', '.join(decisions.get('ceiling_tasks') or []) or 'none',
                         ', '.join(decisions.get('floor_tasks') or []) or 'none', block['decision']]
                        for cond, block in sorted((decisions.get('conditions') or {}).items())]}
    return [verdict, outcome, {
        'title': 'Hypotheses', 'headers': ['Hypothesis', 'Values', 'Supported'], 'rows': [
            [name, '; '.join('%s = %s' % item for item in block.items() if item[0] != 'supported'),
             'yes' if block['supported'] else 'no'] for name, block in sorted(hypotheses.items())]}]


def write_tables(tables):
    lines = ['# Tables of the graphs', '',
             wrap('Each table has the numbers of one graph or of one measure without a graph. The source is '
                  '`audit/metrics.json`.'), '']
    for table in tables:
        if not table:
            continue
        lines += ['## %s' % table['title'], '']
        if table.get('note'):
            lines += [wrap(table['note']), '']
        lines += ['| %s |' % ' | '.join(table['headers']),
                  '|' + '|'.join(['---'] * len(table['headers'])) + '|']
        lines += ['| %s |' % ' | '.join(str(x) for x in row) for row in table['rows']]
        lines.append('')
    (OUT / 'TABLES.md').write_text('\n'.join(lines))
    print('wrote TABLES.md')


def main():
    global OUT
    path = Path(sys.argv[1] if len(sys.argv) > 1 else HERE / 'metrics.json')
    metrics = json.loads(path.read_text())
    OUT = Path(sys.argv[2]) if len(sys.argv) > 2 else HERE / 'graphs'
    OUT.mkdir(parents=True, exist_ok=True)
    tables = [
        claims_graph(metrics), files_graph(metrics), session_reads_graph(metrics),
        condition_graph(metrics, 'total', 'ablation_score.png', 'Total score by condition',
                        'Dots: runs. Short line and bold number: mean of the runs. Lower is worse.', 'Total score',
                        lambda v: '%.1f' % v, score_limits),
        condition_graph(metrics, 'peak_context', 'ablation_context.png', 'Peak context tokens by condition',
                        'The largest context of one request in a run. Lower is better.', 'Peak context tokens',
                        thousands, ratio_limits),
        condition_graph(metrics, 'total_tokens', 'ablation_tokens.png', 'Tokens of a session by condition',
                        'Input and output tokens of all requests in a run. Lower is better. M is one million.',
                        'Tokens', millions, ratio_limits),
        condition_graph(metrics, 'cost_usd', 'ablation_cost.png', 'Cost of a session by condition',
                        'Cost that the endpoint reports for a run. Lower is better.', 'US dollars',
                        usd, ratio_limits),
        condition_graph(metrics, 'instruction_chars', 'ablation_instruction_reads.png',
                        'Instruction text that a session reads, by condition',
                        'Characters that the tools return for the instruction files in a run. Lower is better.',
                        'Characters', thousands, lambda values: (0, max(values) * 1.15 or 1)),
        blind_runs_graph(metrics),
        dimensions_graph(metrics), failures_graph(metrics), reads_graph(metrics), order_graph(metrics),
        curves_graph(metrics),
        context_graph(metrics),
        counts_graph(metrics, 'defects_before_after.png', 'Defects in the instruction text',
                     'Lower is better. Counts at 0d362ae and after the changes.\n'
                     'The 1,735 claims of the audit have no count after the changes: nobody classified them again.\n'
                     'The 17 line anchors are in three dated reports.',
                     [(('inventory', 'links', 'broken'), ('inventory', 'links', 'broken'), 'Broken relative links'),
                      (('stale', 'rows_verified'), ('stale', 'rows_open'), 'Table rows that contradict the code'),
                      (('inventory', 'test_names_without_test', 'count'),
                       ('inventory', 'test_names_without_test', 'count'), 'Unknown test names in documents'),
                      (('inventory', 'links', 'anchors_past_end'), ('inventory', 'links', 'anchors_past_end'),
                       'Line anchors past the end of their target')],
                     0.46,
                     'Table A.3 has 30 rows. Row 10 is not a contradiction: the audit compared the limits of two '
                     'recipes. The 17 line anchors are in three dated reports (Part D of the report).'),
        enforcement_table(metrics),
        review_table(metrics),
        secondary_table(metrics),
    ] + decision_tables(metrics)
    write_tables(tables)
    metrics['graphs'] = {'figures': WRITTEN, 'rendered_utc': datetime.now(timezone.utc).strftime(
        '%Y-%m-%dT%H:%M:%SZ'), 'script': 'audit/graphs.py', 'tables': 'audit/graphs/TABLES.md'}
    path.write_text(json.dumps(metrics, indent=1, sort_keys=True) + '\n')


if __name__ == '__main__':
    main()
